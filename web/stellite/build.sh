#!/usr/bin/env bash
# Builds the page Stellite serves: the client, the core, the page and the game's assets.
#
#   web/stellite/build.sh <out> [--profile release|play] [--assets <compiled-assets-directory>]
#
# <out> is replaced as a whole once every step has succeeded, so a failed build leaves the last
# good one in place. It holds:
#
#   index.html page.mjs core.mjs core-worker.js   the page (this directory)
#   edges.mjs audio.mjs                           upstream's page modules (web/site)
#   pkg/                                          the client for wasm32 and its bindings
#   bedrock-core.wasm wasm_exec.js                the core for js/wasm and Go's runtime glue
#   assets/                                       the startup carriers, the sound bank and their index
#
# The assets are compiled from Mojang's sample pack by `make assets`, which needs the Minecraft
# EULA accepted, and are never committed. `play` builds in a fraction of release's time and is
# what to iterate with; `release` is what ships.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$root"

out=""
profile="release"
assets=".local/assets/compiled"
while [ $# -gt 0 ]; do
  case "$1" in
    --profile) profile="$2"; shift 2 ;;
    --assets) assets="$2"; shift 2 ;;
    -*) echo "unknown option: $1" >&2; exit 2 ;;
    *) out="$1"; shift ;;
  esac
done
if [ -z "$out" ]; then
  echo "usage: web/stellite/build.sh <out> [--profile release|play] [--assets <directory>]" >&2
  exit 2
fi
if [ ! -d "$assets" ]; then
  echo "no compiled assets at $assets; run: make assets" >&2
  exit 1
fi
case "$out" in /*) ;; *) out="$PWD/$out" ;; esac
case "$assets" in /*) ;; *) assets="$PWD/$assets" ;; esac

target="$root/target/web"
mkdir -p "$(dirname "$out")" "$target"
stage="$(mktemp -d "$(dirname "$out")/.stellite-web.XXXXXX")"
trap 'rm -rf "$stage"' EXIT

# The client. The workspace's release profile packs native debug info, which wasm32 rejects.
echo "building the client ($profile)" >&2
CARGO_PROFILE_RELEASE_SPLIT_DEBUGINFO=off cargo build --locked --lib -p web-client \
  --target wasm32-unknown-unknown --profile "$profile" --target-dir "$target"

# The bindings come from the CLI of exactly the wasm-bindgen the client was built against
version="$(awk '/^name = "wasm-bindgen"$/ { getline; gsub(/[" ]/, ""); sub(/^version=/, ""); print; exit }' Cargo.lock)"
bindgen="wasm-bindgen"
if [ "$("$bindgen" --version 2>/dev/null || true)" != "wasm-bindgen $version" ]; then
  bindgen="$target/tools/$version/bin/wasm-bindgen"
  if [ "$("$bindgen" --version 2>/dev/null || true)" != "wasm-bindgen $version" ]; then
    cargo install --locked wasm-bindgen-cli --version "=$version" --root "$target/tools/$version"
  fi
fi
bindgen_args=(--target web --out-dir "$stage/pkg")
if [ "$profile" = "release" ]; then
  bindgen_args+=(--remove-name-section --remove-producers-section)
fi
"$bindgen" "${bindgen_args[@]}" \
  "$target/wasm32-unknown-unknown/$profile/web_client.wasm"

# The core. web-deps writes the go.mod that builds its dependencies from their ordinary sources.
echo "building the core" >&2
(
  cd core
  GOWORK=off go mod download
  modfile="$(go run ./cmd/web-deps -out "$target/core-deps" \
    -native "github.com/pion/,github.com/df-mc/go-nethernet,github.com/coder/websocket")"
  GOWORK=off GOOS=js GOARCH=wasm go build -modfile "$modfile" -trimpath -ldflags="-s -w" \
    -o "$stage/bedrock-core.wasm" ./cmd/bedrock-web-core
  cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" "$stage/wasm_exec.js"
)

cp web/stellite/index.html web/stellite/page.mjs web/stellite/core.mjs web/stellite/core-worker.js "$stage/"
cp web/site/edges.mjs web/site/audio.mjs "$stage/"

# The carriers the client starts from, by the canonical table, with the index it checks them against
echo "indexing the assets" >&2
cargo run --locked -p web-client --bin manifest -- "$assets" --copy-to "$stage/assets" >"$stage/manifest.json"
mv "$stage/manifest.json" "$stage/assets/manifest.json"

# Precompress large Wasm binaries into .br and .gz sidecars inside the staging folder before swapping
precompress_wasm() {
  local src="$1"
  if [ ! -f "$src" ]; then return 0; fi
  if command -v brotli >/dev/null 2>&1; then
    brotli -q 6 -f -o "${src}.br" "$src"
  else
    echo "warning: brotli not found, skipping ${src}.br" >&2
  fi
  if command -v gzip >/dev/null 2>&1; then
    gzip -9 -n -c "$src" > "${src}.gz"
  fi
}
if [ "$profile" = "release" ]; then
  echo "precompressing wasm sidecars" >&2
  precompress_wasm "$stage/pkg/web_client_bg.wasm"
  precompress_wasm "$stage/bedrock-core.wasm"
fi

previous="$out.previous"
rm -rf "$previous"
if [ -e "$out" ]; then mv "$out" "$previous"; fi
mv "$stage" "$out"
rm -rf "$previous"
trap - EXIT
echo "$out"
