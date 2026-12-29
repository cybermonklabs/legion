#!/bin/sh
set -eu

for pair in 'sans-serif=Liberation Sans' 'system-ui=Liberation Sans' 'serif=Liberation Serif' 'monospace=Liberation Mono'; do
  family=${pair%%=*}
  want=${pair#*=}
  got=$(fc-match -f '%{family[0]}' ":family=$family") || {
    echo "fonts: fc-match :family=$family exited non-zero" >&2
    exit 1
  }
  if [ "$got" != "$want" ]; then
    echo "fonts: fc-match :family=$family answered '$got', not '$want'; /etc/fonts/local.conf (packages/daemon/docker/fonts/local.conf) names the font for each generic family" >&2
    exit 1
  fi
  echo "fonts: fc-match :family=$family: $got"
done
