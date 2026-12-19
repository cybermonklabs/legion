#!/bin/sh
# The Debian half of the tar checks' negative control (//packages/daemon/image:tar_control_test), on
# :runtime_base, whose /usr/bin/tar is still Debian's: it shows the checks the image's tar gate runs
# (10-tar-gate.sh) can fail. As the runtime user, it prints `dpkg-query -W tar` and
# `sha256sum /usr/bin/tar`, then runs tar-check.sh on Debian's tar with openat2 answering
# (debian-kernel) and under openat2-enosys (debian-enosys). trixie's tar passes the tar commands on
# both paths and writes outside/f in both jail cases, so each run's lines are every case `pass` but
# jail-rel and jail-abs `escaped`, and the marker says `Debian's tar escapes the jail case: the
# control can fail`. A base whose Debian tar refuses the traversal passes every case on both paths,
# and the marker then says `Debian's tar refuses the jail case`, which fails nothing: the tar-pin
# proof reports each day that a stock tar passes. Anything else fails: a run that exits 3 (its probe
# did not answer as its path needs, so it proves nothing), and any other shape. The two runs'
# `tar-check:` lines and the marker are printed.
    set -eu; \
    scratch="$(mktemp -d)"; export TMPDIR="$scratch" OPENAT2_ENOSYS=/probe/files/tar/openat2-enosys; \
    package="$(dpkg-query -W tar)"; echo "tar-control: dpkg-query -W tar: $package"; \
    debian_sha="$(sha256sum /usr/bin/tar)"; echo "tar-control: sha256sum /usr/bin/tar: $debian_sha"; \
    if sh /probe/files/tar/tar-check.sh /usr/bin/tar kernel debian-kernel > "$scratch/debian-kernel" 2>&1; then kernel=0; else kernel=$?; fi; \
    cat "$scratch/debian-kernel"; \
    if /probe/files/tar/openat2-enosys run sh /probe/files/tar/tar-check.sh /usr/bin/tar enosys debian-enosys > "$scratch/debian-enosys" 2>&1; then enosys=0; else enosys=$?; fi; \
    cat "$scratch/debian-enosys"; \
    for status in "$kernel" "$enosys"; do \
      [ "$status" != 3 ] || { echo "tar-control: a tar-check.sh run exited 3: its probe did not answer as its path needs, so the control proves nothing" >&2; exit 1; }; \
    done; \
    sed -n '/^tar-check: /p' "$scratch/debian-kernel" "$scratch/debian-enosys" > "$scratch/tar-check"; \
    shape() { \
      for name in create extract create-gzip extract-gzip create-nested list-nested tree-plain tree-gzip; do printf 'tar-check: %s %s pass\n' "$1" "$name"; done; \
      printf 'tar-check: %s jail-rel %s\ntar-check: %s jail-abs %s\ntar-check: %s %s\n' "$1" "$2" "$1" "$2" "$1" "$3"; \
    }; \
    result() { \
      got="$(sed -n "/^tar-check: $1 /p" "$scratch/tar-check")"; \
      if [ "$2" = 1 ] && [ "$got" = "$(shape "$1" escaped FAIL)" ]; then echo escapes; \
      elif [ "$2" = 0 ] && [ "$got" = "$(shape "$1" pass PASS)" ]; then echo refuses; \
      else echo other; fi; \
    }; \
    kernel="$(result debian-kernel "$kernel")"; enosys="$(result debian-enosys "$enosys")"; \
    case "$kernel $enosys" in \
      "escapes escapes") echo "Debian's tar escapes the jail case: the control can fail" > "$scratch/marker" ;; \
      "refuses refuses") echo "Debian's tar refuses the jail case" > "$scratch/marker" ;; \
      *) echo "tar-control: Debian's tar gave neither expected shape (debian-kernel: $kernel, debian-enosys: $enosys); its runs are above" >&2; exit 1 ;; \
    esac; \
    echo "tar-control: $(cat "$scratch/marker")"; \
    rm -rf "$scratch"
