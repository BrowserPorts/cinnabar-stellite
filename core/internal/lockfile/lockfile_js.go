//go:build js

package lockfile

import (
	"io"
	"sync"
)

// held is every path leased in this page. A page is one process with no file locks, and a
// second page's core has its own files, so a lease only has to exclude this page's own holders.
var held = struct {
	sync.Mutex
	paths map[string]struct{}
}{paths: map[string]struct{}{}}

type lease struct {
	path string
	once sync.Once
}

// tryAcquire attempts one non-blocking lease on path among this page's holders.
func tryAcquire(path string) (io.Closer, bool, error) {
	held.Lock()
	defer held.Unlock()
	if _, busy := held.paths[path]; busy {
		return nil, true, nil
	}
	held.paths[path] = struct{}{}
	return &lease{path: path}, false, nil
}

// Close releases the lease once.
func (l *lease) Close() error {
	l.once.Do(func() {
		held.Lock()
		delete(held.paths, l.path)
		held.Unlock()
	})
	return nil
}
