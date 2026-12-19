#!/bin/sh
# The image's tar gate: /usr/bin/tar is GNU tar, the one file of layer 10 (its sha256 the build's
# tar.sha256), found first on PATH, and dpkg's database diverts Debian's tar to
# /usr/libexec/tar.debian, a path on no PATH, so a later install of Debian's tar package writes its
# binary there and never over GNU tar. Then tar-check.sh's cases, with openat2 answering and under
# openat2-enosys, and tar-options.sh's, under openat2-enosys. The negative control that shows these
# checks can fail is tar-control.sh, on :runtime_base (//packages/daemon/image:tar_control_test).
    set -eu; \
    scratch="$(mktemp -d)"; export TMPDIR="$scratch" OPENAT2_ENOSYS=/probe/files/tar/out/openat2-enosys; \
    resolved="$(readlink -f /usr/bin/tar)"; echo "tar: readlink -f /usr/bin/tar: $resolved"; test "$resolved" = /usr/bin/tar; \
    found="$(command -v tar)"; echo "tar: command -v tar: $found"; test "$found" = /usr/bin/tar; \
    image="$(sha256sum /usr/bin/tar)"; echo "tar: sha256sum /usr/bin/tar: $image"; \
    sha256sum --check --strict /probe/files/tar/out/tar.sha256; \
    diversion="$(dpkg-divert --list /usr/bin/tar)"; echo "tar: dpkg-divert --list /usr/bin/tar: $diversion"; \
    test "$diversion" = 'local diversion of /usr/bin/tar to /usr/libexec/tar.debian'; \
    sh /probe/files/tar/tar-check.sh /usr/bin/tar kernel image-kernel; \
    /probe/files/tar/out/openat2-enosys run sh /probe/files/tar/tar-check.sh /usr/bin/tar enosys image-enosys; \
    /probe/files/tar/out/openat2-enosys run sh /probe/files/tar/tar-options.sh /usr/bin/tar; \
    rm -rf "$scratch"
