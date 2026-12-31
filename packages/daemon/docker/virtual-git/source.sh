#!/bin/sh
set -eu

revision=$1
output=$2
prefix=/opt/legion/virtual-git
case $revision in
    *[!0123456789abcdef]*) length=0 ;;
    *) length=${#revision} ;;
esac
if [ "$length" -ne 40 ]; then
    printf 'virtual workspace Git: LEGION_REVISION is "%s", not the 40 lower-case hex digits of a Legion commit\n' "$revision" >&2
    exit 1
fi
test -d "$output$prefix"
version=$(dpkg-query -W -f '${source:Version}' git)
cat > "$output$prefix/source.txt" <<EOF
Debian git source package $version: https://snapshot.debian.org/package/git/$version/
Legion's patch and build script: packages/daemon/docker/virtual-git in
https://github.com/cybermonklabs/legion at commit $revision.
License terms: $prefix/COPYING and $prefix/copyright.
EOF
