#!/usr/bin/env bash
# Scratch probe for INFRA-8856: does e2e/own-network.sh work inside linux-sandbox in the browser
# container, with the declared unshare and ip on its PATH? Runs no browser test.
set -uo pipefail
echo "probe: uid=$(id -u) gid=$(id -g) sandbox netns=$(readlink /proc/self/ns/net)"
echo "probe: unshare=$(command -v unshare) ip=$(command -v ip)"
unshare --version
ip -V
echo "probe: the sandbox's own addresses:"
ip -o address || echo "probe: ip -o address failed outside the namespace"
echo "probe: /ms-playwright holds: $(ls /ms-playwright 2>&1 | tr '\n' ' ')"
echo "probe: /usr/lib/postgresql/18/bin/postgres: $(/usr/lib/postgresql/18/bin/postgres --version 2>&1)"
status=0
packages/dispatch/e2e/own-network.sh bash -c '
  echo "inside: uid=$(id -u) netns=$(readlink /proc/self/ns/net)"
  ip -o address
  if timeout 5 bash -c "exec 3<>/dev/tcp/1.1.1.1/443" 2>/dev/null; then echo "inside: REACHED 1.1.1.1:443"; exit 3; fi
  echo "inside: 1.1.1.1:443 refused, as expected"
  if timeout 5 getent hosts example.com; then echo "inside: RESOLVED example.com"; exit 4; fi
  echo "inside: example.com does not resolve, as expected"
  python3 -c "import socket; s=socket.socket(); s.bind((\"127.0.0.1\", 0)); s.listen(); c=socket.create_connection(s.getsockname()); print(\"inside: loopback connect ok\")"
' || status=$?
echo "probe: own-network.sh exited $status"
exit "$status"
