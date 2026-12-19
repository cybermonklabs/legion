#!/usr/bin/env bash
# The go_env genrule's command (BUILD.bazel): writes <out>, the go.env of the image's /opt/go, from
# <stock>, the go.env of the SDK go.work selects. Its GOPROXY line becomes the image's warm module
# cache, then proxy.golang.org, then direct, each `|`-separated, so a go command falls through to
# the next source after any error: a module or version query the cache cannot answer still reaches
# proxy.golang.org. CGO_ENABLED=0 follows its last line. A stock go.env with no GOPROXY= line is
# refused, since the image would then ship go's default proxy alone.
#
# The two settings are go.env defaults rather than variables of the image: a pod gives every role
# a GOMODCACHE on the issue volume, so the image's cache reaches a role as a proxy, and a variable
# of the image is one a deployment's pod settings may not set, where the process environment, and
# so a role or an operator, outranks go.env.
#
# Usage: go-env.sh <stock go.env> <out>
set -euo pipefail

stock=$1 out=$2
warm='GOPROXY=file:///home/legion/go/pkg/mod/cache/download|https://proxy.golang.org|direct'
grep -q '^GOPROXY=' "$stock" || {
  echo "go_env: $stock holds no GOPROXY= line for the image's go.env to replace" >&2
  exit 1
}
sed "s#^GOPROXY=.*#$warm#" "$stock" > "$out"
printf 'CGO_ENABLED=0\n' >> "$out"
