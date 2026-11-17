// Command web-deps prepares the dependencies the page's core is compiled against.
//
// The core runs in the page as js/wasm, and reaches the network over Wisp streams rather than
// the browser's own APIs. Two kinds of dependency file stand in the way of that build. Go lets
// no build replace a file in the module cache, so each module that has one is copied out, put
// right in the copy, and named by a replace directive in a go.mod written beside the copies:
//
//   - Libraries that keep a second implementation for GOOS=js on top of the browser's APIs, as
//     Pion does with the browser's WebRTC. The core needs their ordinary implementation, whose
//     sockets it supplies itself, so in the modules named by -native the js tag is made false:
//     files held back from js are let in, and files written for js are left out.
//   - Single files that cannot compile for js. Each has a replacement under -patches, laid out
//     by import path, which stands in for the file of the same name. An empty replacement
//     removes the file, and a replacement with no original adds one.
//
// It prints the path of the go.mod, for `GOWORK=off go build -modfile`. The module's own go.mod
// is never changed.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/build/constraint"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// module is the part of `go list -m -json` this command reads.
type module struct {
	Path    string
	Dir     string
	Replace *module
}

func main() {
	out := flag.String("out", "", "directory the copied modules and the go.mod are written to")
	patches := flag.String("patches", "", "directory of replacement files, laid out by import path")
	native := flag.String("native", "", "comma-separated module path prefixes built with their non-js files")
	flag.Parse()
	if *out == "" {
		fail(errors.New("web-deps: -out is required"))
	}
	path, err := prepare(*out, *patches, strings.Split(*native, ","))
	if err != nil {
		fail(err)
	}
	fmt.Println(path)
}

// fail reports the one error a run ends on.
func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// prepare copies and corrects the modules under out and returns the path of their go.mod.
func prepare(out, patches string, native []string) (string, error) {
	out, err := filepath.Abs(out)
	if err != nil {
		return "", err
	}
	modules, err := listModules()
	if err != nil {
		return "", err
	}
	patched := map[string][]patch{}
	if patches != "" {
		if patched, err = readPatches(patches, modules); err != nil {
			return "", err
		}
	}
	if err := os.RemoveAll(out); err != nil {
		return "", err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return "", err
	}
	modfile := filepath.Join(out, "go.mod")
	for _, name := range []string{"go.mod", "go.sum"} {
		if err := copyFile(name, filepath.Join(out, name)); err != nil {
			return "", err
		}
	}
	for _, mod := range modules {
		rewrite := hasPrefix(mod.Path, native)
		if mod.Dir == "" || (!rewrite && len(patched[mod.Path]) == 0) {
			continue
		}
		copied := filepath.Join(out, "modules", filepath.FromSlash(mod.Path))
		if err := copyModule(mod.Dir, copied, rewrite); err != nil {
			return "", fmt.Errorf("web-deps: %s: %w", mod.Path, err)
		}
		for _, change := range patched[mod.Path] {
			target := filepath.Join(copied, change.relative)
			if change.remove {
				err = os.Remove(target)
			} else if err = os.MkdirAll(filepath.Dir(target), 0o755); err == nil {
				err = copyFile(change.source, target)
			}
			if err != nil {
				return "", fmt.Errorf("web-deps: patch %s: %w", change.source, err)
			}
		}
		edit := exec.Command("go", "mod", "edit", "-replace", mod.Path+"="+copied, modfile)
		edit.Env = append(os.Environ(), "GOWORK=off")
		if output, err := edit.CombinedOutput(); err != nil {
			return "", fmt.Errorf("web-deps: replace %s: %w: %s", mod.Path, err, output)
		}
	}
	return modfile, nil
}

// listModules returns the module's own build list with each module's directory on disk.
func listModules() ([]module, error) {
	command := exec.Command("go", "list", "-m", "-json", "all")
	command.Env = append(os.Environ(), "GOWORK=off")
	command.Stderr = os.Stderr
	data, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("web-deps: list modules: %w", err)
	}
	var modules []module
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	for decoder.More() {
		var mod module
		if err := decoder.Decode(&mod); err != nil {
			return nil, err
		}
		if mod.Replace != nil && mod.Replace.Dir != "" {
			mod.Dir = mod.Replace.Dir
		}
		modules = append(modules, mod)
	}
	// Longest path first, so a nested module claims its own packages.
	sort.Slice(modules, func(i, j int) bool { return len(modules[i].Path) > len(modules[j].Path) })
	return modules, nil
}

// hasPrefix reports whether path is one of the named modules or lies below one.
func hasPrefix(path string, prefixes []string) bool {
	for _, prefix := range prefixes {
		prefix = strings.TrimSpace(prefix)
		if prefix != "" && (path == strings.TrimSuffix(prefix, "/") || strings.HasPrefix(path, prefix)) {
			return true
		}
	}
	return false
}

// copyModule copies a module out of the read-only cache, making js false in its files if asked.
func copyModule(from, to string, rewrite bool) error {
	return filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		name := entry.Name()
		if !rewrite || !strings.HasSuffix(name, ".go") {
			return copyFile(path, target)
		}
		if heldToJS(name) {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		source, err = withoutJS(source)
		if err != nil {
			return fmt.Errorf("%s: %w", relative, err)
		}
		return os.WriteFile(target, source, 0o644)
	})
}

// copyFile copies one file's bytes into a writable file.
func copyFile(from, to string) error {
	source, err := os.Open(from)
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(target, source); err != nil {
		_ = target.Close()
		return err
	}
	return target.Close()
}

// heldToJS reports whether a file's name alone holds it to GOOS=js, which no edit can lift.
func heldToJS(name string) bool {
	parts := strings.Split(strings.TrimSuffix(strings.TrimSuffix(name, ".go"), "_test"), "_")
	last := parts[len(parts)-1]
	return len(parts) > 1 && (last == "js" || last == "wasm" && len(parts) > 2 && parts[len(parts)-2] == "js")
}

// withoutJS returns a file's source with the js term of its build constraint made false.
func withoutJS(source []byte) ([]byte, error) {
	lines := strings.Split(string(source), "\n")
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "package ") {
			break
		}
		if !constraint.IsGoBuild(trimmed) {
			continue
		}
		expression, err := constraint.Parse(trimmed)
		if err != nil {
			return nil, err
		}
		lines[index] = "//go:build " + withoutTag(expression).String()
		return []byte(strings.Join(lines, "\n")), nil
	}
	return source, nil
}

// withoutTag rewrites a constraint so the js term reads false and !js reads true, whatever js is
// in the build that compiles it.
func withoutTag(expression constraint.Expr) constraint.Expr {
	switch node := expression.(type) {
	case *constraint.TagExpr:
		if node.Tag == "js" {
			// False in every build, so it stands for the js term.
			return &constraint.AndExpr{X: &constraint.TagExpr{Tag: "js"}, Y: &constraint.NotExpr{X: &constraint.TagExpr{Tag: "js"}}}
		}
		return node
	case *constraint.NotExpr:
		return &constraint.NotExpr{X: withoutTag(node.X)}
	case *constraint.AndExpr:
		return &constraint.AndExpr{X: withoutTag(node.X), Y: withoutTag(node.Y)}
	case *constraint.OrExpr:
		return &constraint.OrExpr{X: withoutTag(node.X), Y: withoutTag(node.Y)}
	}
	return expression
}

// patch is one replacement file and where it lands in its module.
type patch struct {
	source   string
	relative string
	remove   bool
}

// readPatches groups the replacements under root by the module each belongs to.
func readPatches(root string, modules []module) (map[string][]patch, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	patched := map[string][]patch{}
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		imported := filepath.ToSlash(relative)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		for _, mod := range modules {
			if strings.HasPrefix(imported, mod.Path+"/") {
				patched[mod.Path] = append(patched[mod.Path], patch{
					source:   path,
					relative: filepath.FromSlash(strings.TrimPrefix(imported, mod.Path+"/")),
					remove:   info.Size() == 0,
				})
				return nil
			}
		}
		return fmt.Errorf("web-deps: %s belongs to no module in the build list", imported)
	})
	return patched, err
}
