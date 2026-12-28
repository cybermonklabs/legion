#!/bin/sh
set -eu

patch_file=$1
output=$2
prefix=/opt/legion/virtual-git
version=$(dpkg-query -W -f '${source:Version}' git)
printf 'Building virtual workspace Git from Debian git %s\n' "$version"

apt-get source --download-only --only-source "git=$version"
dpkg-source -x "git_${version#*:}.dsc" source
cd source
if ! patch --batch --forward --fuzz=0 --no-backup-if-mismatch -p1 < "$patch_file"; then
    echo "Rebase the cache-tree patch for Debian git $version, or remove it if stock Git passes check.sh" >&2
    exit 1
fi

# Match Debian's GnuTLS curl, PCRE2 and system configuration, with a private
# prefix so Git's subprocesses use the helpers built with it.
set -- prefix="$prefix" sysconfdir=/etc mandir=/usr/share/man \
    NO_OPENSSL=1 USE_LIBPCRE2=1 NO_TCLTK=1 NO_INSTALL_HARDLINKS=1 \
    NO_CROSS_DIRECTORY_HARDLINKS=1 NO_PERL_CPAN_FALLBACKS=1 \
    PYTHON_PATH=/usr/bin/python3 DEFAULT_PAGER=pager DEFAULT_EDITOR=editor \
    "CFLAGS=$(dpkg-buildflags --get CFLAGS) $(dpkg-buildflags --get CPPFLAGS)" \
    "LDFLAGS=$(dpkg-buildflags --get LDFLAGS) -Wl,--strip-debug"
make -j "$(nproc)" "$@" all
make "$@" -C t -j "$(nproc)" t0090-cache-tree.sh t0410-partial-clone.sh t0411-clone-from-partial.sh t2011-checkout-invalid-head.sh
make "$@" DESTDIR="$output" install

install -m 0644 COPYING "$output$prefix/COPYING"
install -m 0644 debian/copyright "$output$prefix/copyright"
cat > "$output$prefix/source.txt" <<EOF
Debian git source package $version: https://snapshot.debian.org/package/git/$version/
Legion's patch and build script: packages/daemon/docker/virtual-git in
https://github.com/cybermonklabs/legion at the image's org.opencontainers.image.revision.
License terms: $prefix/COPYING and $prefix/copyright.
EOF
