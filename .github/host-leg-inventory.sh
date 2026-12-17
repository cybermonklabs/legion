#!/usr/bin/env bash
# runner-programs.sh <runner_tools.txt> <out dir>: what a GitHub runner image gives a host leg
# before its own install steps, for the host-leg image to match: per program name (the runner
# hash's list, then the ones the leg's setup and test-docker.sh run), the path PATH resolves, the
# real path, its Debian package and version (or "-" off dpkg), and the first line of --version for
# the programs whose release can change a test; then every installed package, the PostgreSQL trees
# off PATH, the locales, Git's exec path, PyYAML and Docker's versions. "absent" is a real answer:
# a test that skips without a program must keep skipping in the container.
set -uo pipefail
list=$1 out=$2
mkdir -p "$out"
extra="strace tmux zsh fish docker dockerd containerd runc iptables ip6tables ip sudo systemd-run gh yq node npm npx python3 java bazelisk kubectl kind helm pulumi go gofmt bun jj lake elan uv crane changie make g++ pkg-config psql initdb pg_ctl postgres locale-gen unshare nsenter setfacl"
{
  for name in $(grep -v '^#' "$list") $extra; do
    path=$(command -v "$name" 2> /dev/null) || { printf '%s\tabsent\n' "$name"; continue; }
    real=$(readlink -f "$path")
    owner=$(dpkg-query -S "$real" 2> /dev/null | head -1 | cut -d: -f1) || owner=
    [ -n "$owner" ] || owner=$(dpkg-query -S "$path" 2> /dev/null | head -1 | cut -d: -f1) || owner=
    version=-
    [ -z "$owner" ] || version=$(dpkg-query -W -f='${Version}' "$owner" 2> /dev/null)
    printf '%s\t%s\t%s\t%s\t%s\n' "$name" "$path" "$real" "${owner:--}" "$version"
  done
} | sort -u > "$out/programs.tsv"
for name in git gh yq node npm python3 jq docker dockerd containerd runc tmux zsh strace curl perl bash make gcc java helm pulumi kubectl psql; do
  command -v "$name" > /dev/null 2>&1 || continue
  case $name in
    java) v=$("$name" -version 2>&1 | head -1) ;;
    *) v=$("$name" --version 2>&1 | head -1) ;;
  esac
  printf '%s\t%s\n' "$name" "$v"
done > "$out/versions.tsv"
dpkg-query -W -f='${Package}\t${Version}\t${Architecture}\n' | sort > "$out/packages.tsv"
ls -d /usr/lib/postgresql/*/bin 2> /dev/null > "$out/postgresql.txt"
locale -a > "$out/locales.txt" 2>&1
ls "$(git --exec-path 2> /dev/null)" > "$out/git-exec-path.txt" 2>&1
python3 -c 'import yaml; print(yaml.__version__, yaml.__file__)' > "$out/pyyaml.txt" 2>&1
docker version --format '{{.Server.Version}} {{.Server.APIVersion}} client {{.Client.Version}}' > "$out/docker.txt" 2>&1
{ docker compose version; docker buildx version; ls -la /usr/libexec/docker/cli-plugins /usr/local/lib/docker/cli-plugins "$HOME/.docker/cli-plugins" 2>&1; } > "$out/docker-plugins.txt" 2>&1
id > "$out/id.txt"; getent group docker >> "$out/id.txt"; ls -ln /var/run/docker.sock >> "$out/id.txt" 2>&1
printf '%s %s %s\n' "${ImageOS:-?}" "${ImageVersion:-?}" "$(uname -m)" > "$out/image.txt"
echo "PATH=$PATH" >> "$out/image.txt"
wc -l "$out"/*.tsv
