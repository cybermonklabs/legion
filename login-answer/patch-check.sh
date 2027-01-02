#!/usr/bin/env bash
# patch-check.sh: each stored fault that touches the files that part 5 changes, tried on w-login as the apply test does
cd /legion/scratch/tmp/impl/w-login || exit 2
L=/legion/scratch/tmp/impl/login-answer/patches5.txt
[ -s "$L" ] || grep -rlE '^\+\+\+ b/packages/envoy/(cmd/cipherd/[a-z_]*\.go|internal/cipher/identity/boot/|internal/cipher/natslogin/)' packages/envoy --include='*.patch' | sort >"$L"
while read -r f; do o=$(patch -p1 --batch --forward --dry-run -d . -i "$f" 2>&1) || echo "FAIL ${f##*/}: $(echo "$o" | grep -v '^checking' | tr '\n' ' ' | cut -c1-200)"; done <"$L"
echo "tried $(wc -l <"$L")"
