#!/usr/bin/env bash
# packages/envoy/image/image-listing.test.sh
#
# Tests image-listing.sh. A stand-in `docker` first on PATH records each call and plays one image:
# `image inspect` prints its configuration only for DOCKER_IMAGE, `create` names a container,
# `export` writes a tar of the image's files made here (in no sorted order, with the paths Docker
# adds to every container among them), `run ... dpkg-query` prints its packages and `rm` removes
# the container. No image is built or run. The cases:
#
#   1. the listing: the configuration's fields in their order with sorted keys, every file but the
#      container's own with its kind, owner, mode and size and digest, link target or device, sorted
#      by path; /etc/passwd and /etc/group line by line; the packages sorted; the container removed;
#   2. an image that is not in Docker: it exits 1 naming it, and creates no container;
#   3. dpkg-query fails, and 4. the export fails: it exits 1 naming the step, and removes the
#      container;
#   5. no argument, and an empty one: it exits 2 with its usage, and docker does not run.
#
# It prints a PASS: or FAIL: line per property and then `image-listing.test.sh: passed` or
# `image-listing.test.sh: failed (<n> of <m>)`, and exits 0 or 1.
#
# Usage: packages/envoy/image/image-listing.test.sh
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
script="$root/packages/envoy/image/image-listing.sh"
work="$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/image-listing-test.XXXXXX")"
trap 'rm -rf -- "$work"' EXIT

image=legion-built/packages/envoy/image:listener

passed=0
failed=0
check() { # <property> <true|false> <what was seen>
  if [ "$2" = true ]; then
    passed=$((passed + 1))
    echo "PASS: $1"
  else
    failed=$((failed + 1))
    echo "FAIL: $1 ($3)"
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
holds() { case $1 in *"$2"*) echo true ;; *) echo false ;; esac; }

mkdir -p "$work/bin"
cat >"$work/bin/docker" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$DOCKER_LOG"
case "$1" in
  image)
    [ "$2 $3 $4" = "inspect --format {{json .Config}}" ] && [ "$5" = "$DOCKER_IMAGE" ] || {
      echo "Error: No such image: $5" >&2
      exit 1
    }
    cat "$DOCKER_CONFIG"
    ;;
  create)
    [ "$2 $3 $4" = "--network none $DOCKER_IMAGE" ] || exit 125
    echo c0ffee
    ;;
  export)
    [ "$2" = c0ffee ] && [ -z "${DOCKER_EXPORT_FAIL:-}" ] || {
      echo "Error: export failed" >&2
      exit 1
    }
    cat "$DOCKER_EXPORT"
    ;;
  run)
    [ "$2 $3 $4 $5 $6 $7 $8 $9" = "--rm --network none --entrypoint dpkg-query $DOCKER_IMAGE -W -f" ] || exit 125
    [ -z "${DOCKER_DPKG_FAIL:-}" ] || exit 2
    printf '%s\n' 'zlib1g:amd64 1:1.2.13.dfsg-1 installed' 'curl:amd64 7.88.1-10+deb12u14 installed' \
      'base-files:amd64 12.4+deb12u13 installed'
    ;;
  rm)
    [ "$2 $3" = "--force c0ffee" ] || exit 125
    echo c0ffee
    ;;
  *) exit 125 ;;
esac
EOF
chmod +x "$work/bin/docker"

printf '%s' '{"Labels":{"org.opencontainers.image.source":"https://github.com/cybermonklabs/legion","a":"1"},"User":"envoy","Env":["PATH=/usr/bin","DISPATCH_WEB_DIST=/srv/dispatch-web"],"Entrypoint":["envoy-listener"],"Cmd":null,"WorkingDir":"","ExposedPorts":{"9020/tcp":{}},"Healthcheck":{"Test":["CMD-SHELL","curl"],"Interval":30000000000}}' >"$work/config.json"

passwd=$'root:x:0:0:root:/root:/bin/bash\nenvoy:x:999:999::/home/envoy:/bin/sh\n'
group=$'root:x:0:\nenvoy:x:999:\n'
python3 - "$work/export.tar" "$passwd" "$group" <<'PY'
import io, sys, tarfile

out, passwd, group = sys.argv[1:]
with tarfile.open(out, "w", format=tarfile.GNU_FORMAT) as tar:
    def add(name, kind, mode, uid=0, gid=0, data=None, link=None, device=None):
        info = tarfile.TarInfo(name)
        info.type, info.mode, info.uid, info.gid = kind, mode, uid, gid
        if link is not None:
            info.linkname = link
        if device is not None:
            info.devmajor, info.devminor = device
        if data is not None:
            info.size = len(data)
            tar.addfile(info, io.BytesIO(data))
        else:
            tar.addfile(info)
    add("./", tarfile.DIRTYPE, 0o755)
    add("usr/bin/orig", tarfile.REGTYPE, 0o755, data=b"original\n")
    add("usr/bin/hard", tarfile.LNKTYPE, 0o755, link="usr/bin/orig")
    add("srv/dispatch-web/", tarfile.DIRTYPE, 0o755, uid=999, gid=999)
    add("etc/", tarfile.DIRTYPE, 0o755)
    add("etc/passwd", tarfile.REGTYPE, 0o644, data=passwd.encode())
    add("etc/group", tarfile.REGTYPE, 0o644, data=group.encode())
    add("etc/ssl/certs/x.pem", tarfile.SYMTYPE, 0o777, link="/usr/share/ca-certificates/x.crt")
    add("tmp/", tarfile.DIRTYPE, 0o1777)
    add("dev/", tarfile.DIRTYPE, 0o755)
    add("dev/zero", tarfile.CHRTYPE, 0o666, device=(1, 5))
    for name in (".dockerenv", "etc/hostname", "etc/hosts", "etc/resolv.conf", "dev/console"):
        add(name, tarfile.REGTYPE, 0o644, data=b"the container's own\n")
    add("dev/pts/", tarfile.DIRTYPE, 0o755)
    add("dev/shm/", tarfile.DIRTYPE, 0o1777)
PY

digest() { printf '%s' "$1" | sha256sum | cut -d' ' -f1; }

# run <case> <argument>...: the script, from $work, with the stand-in docker.
run() {
  local case=$1
  shift
  rm -f "$work/$case.log"
  set +e
  (cd "$work" && env PATH="$work/bin:$PATH" DOCKER_LOG="$work/$case.log" DOCKER_IMAGE="$image" \
    DOCKER_CONFIG="$work/config.json" DOCKER_EXPORT="$work/export.tar" bash "$script" "$@") \
    >"$work/$case.out" 2>"$work/$case.err"
  status=$?
  set -e
  out=$(<"$work/$case.out")
  err=$(<"$work/$case.err")
  calls=$(cat "$work/$case.log" 2>/dev/null || true)
}

echo "case 1: the listing of an image"
run listing "$image"
check "exits 0" "$(is "$status" 0)" "exit $status, stderr $err"
want=$(printf '%s\n' \
  'config Entrypoint ["envoy-listener"]' \
  'config Cmd null' \
  'config User "envoy"' \
  'config WorkingDir ""' \
  'config Env ["PATH=/usr/bin","DISPATCH_WEB_DIST=/srv/dispatch-web"]' \
  'config ExposedPorts {"9020/tcp":{}}' \
  'config Volumes null' \
  'config Labels {"a":"1","org.opencontainers.image.source":"https://github.com/cybermonklabs/legion"}' \
  'config Healthcheck {"Interval":30000000000,"Test":["CMD-SHELL","curl"]}' \
  'config StopSignal null' \
  'file /dev d 0:0 0755' \
  'file /dev/zero c 0:0 0666 1,5' \
  'file /etc d 0:0 0755' \
  "file /etc/group f 0:0 0644 ${#group} sha256:$(digest "$group")" \
  "file /etc/passwd f 0:0 0644 ${#passwd} sha256:$(digest "$passwd")" \
  'file /etc/ssl/certs/x.pem l 0:0 0777 -> /usr/share/ca-certificates/x.crt' \
  'file /srv/dispatch-web d 999:999 0755' \
  'file /tmp d 0:0 1777' \
  'file /usr/bin/hard h 0:0 0755 -> usr/bin/orig' \
  "file /usr/bin/orig f 0:0 0755 9 sha256:$(digest $'original\n')" \
  'passwd root:x:0:0:root:/root:/bin/bash' \
  'passwd envoy:x:999:999::/home/envoy:/bin/sh' \
  'group root:x:0:' \
  'group envoy:x:999:' \
  'package base-files:amd64 12.4+deb12u13 installed' \
  'package curl:amd64 7.88.1-10+deb12u14 installed' \
  'package zlib1g:amd64 1:1.2.13.dfsg-1 installed')
check "prints the configuration, the files, the accounts and the packages, each in its order" \
  "$(is "$out" "$want")" "diff: $(diff <(echo "$want") <(echo "$out") | tr '\n' ';')"
check "lists none of the paths Docker writes into every container" \
  "$(is "$(grep -cE '^file /(\.dockerenv|etc/hostname|etc/hosts|etc/resolv\.conf|dev/console|dev/pts|dev/shm)( |$)' <<<"$out")" 0)" "stdout $out"
check "creates the container with no network, exports it, runs dpkg-query and removes the container" \
  "$(is "$(cut -d' ' -f1-4 <<<"$calls")" "$(printf '%s\n' "image inspect --format {{json" \
    "create --network none $image" "export c0ffee" "run --rm --network none" "rm --force c0ffee")")" \
  "docker got: $(tr '\n' ';' <<<"$calls")"

echo "case 2: an image that is not in Docker"
run absent legion-built/packages/envoy/image:absent
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names the image" "$(holds "$err" "image-listing.sh: the image legion-built/packages/envoy/image:absent is not in the Docker of")" "stderr $err"
check "creates no container" "$(is "$(holds "$calls" "create")" false)" "docker got: $(tr '\n' ';' <<<"$calls")"

echo "case 3: dpkg-query fails in the image"
DOCKER_DPKG_FAIL=1 run dpkg "$image"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names dpkg-query" "$(holds "$err" "image-listing.sh: dpkg-query in $image failed")" "stderr $err"
check "removes the container" "$(holds "$calls" "rm --force c0ffee")" "docker got: $(tr '\n' ';' <<<"$calls")"

echo "case 4: the export fails"
DOCKER_EXPORT_FAIL=1 run export "$image"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names the export" "$(holds "$err" "image-listing.sh: docker export of a container of $image")" "stderr $err"
check "runs no dpkg-query" "$(is "$(holds "$calls" "dpkg-query")" false)" "docker got: $(tr '\n' ';' <<<"$calls")"
check "removes the container" "$(holds "$calls" "rm --force c0ffee")" "docker got: $(tr '\n' ';' <<<"$calls")"

echo "case 5: no argument, and an empty one"
run bare
check "no argument exits 2" "$(is "$status" 2)" "exit $status"
check "no argument prints the usage" "$(holds "$err" "usage: image-listing.sh <image>")" "stderr $err"
check "no argument runs no docker" "$(is "$calls" "")" "docker got: $(tr '\n' ';' <<<"$calls")"
run empty ""
check "an empty argument exits 2" "$(is "$status" 2)" "exit $status"
check "an empty argument runs no docker" "$(is "$calls" "")" "docker got: $(tr '\n' ';' <<<"$calls")"

if [ "$failed" -eq 0 ]; then
  echo "image-listing.test.sh: passed"
else
  echo "image-listing.test.sh: failed ($failed of $((passed + failed)))"
  exit 1
fi
