set -euo pipefail
mkdir -p /work/out $TMPDIR/ff
curl -fsSL -o $TMPDIR/ff.tar.xz https://github.com/BtbN/FFmpeg-Builds/releases/download/autobuild-2027-01-01-12-40/ffmpeg-n8.1.4-55-g7a270aa3e4-linux64-gpl-8.1.tar.xz
echo "739b008add494213900858a797762db9391e815de48af2bdcd082545f0d8011f  $TMPDIR/ff.tar.xz" | sha256sum -c -
tar -xJf $TMPDIR/ff.tar.xz -C $TMPDIR/ff --strip-components=1
export PATH=$TMPDIR/ff/bin:$PATH
# shellcheck shell=bash
T=$(mktemp -d "$TMPDIR/tools.XXXXXX"); mkdir -p "$T/bin" "$T/py" "$T/tmux"
get() { curl -fsSL -o "$T/$1" "$2"; echo "$3  $T/$1" | sha256sum -c - >/dev/null; }
get tmux.tgz https://github.com/tmux/tmux-builds/releases/download/v3.8a/tmux-3.8a-linux-x86_64.tar.gz 246a351ab97115f5ed73b76e34cf483e7fdfbee36ba0b1d2ccac6b3210b59c20
tar -xzf "$T/tmux.tgz" -C "$T/tmux" --no-same-owner; cp "$(find "$T/tmux" -type f -name 'tmux*' -perm -u+x | sed -n 1p)" "$T/bin/tmux"
get agg https://github.com/asciinema/agg/releases/download/v1.9.0/agg-x86_64-unknown-linux-musl ddcbf6ca044c8ac3a434dcb9ee89fb9e3be87209982b7c2adb55f782e8f0f390
install -m 755 "$T/agg" "$T/bin/agg"
get asciinema.whl https://files.pythonhosted.org/packages/55/72/d79812aa210d411f7659fde4bbb1d5ef0e80950ff70f98bfdc57e12787dc/asciinema-2.4.0-py3-none-any.whl 249ccf108509d643ddaf38979dac48c99e9e251f597173d8553a30d7a6423104
python3 -I -m zipfile -e "$T/asciinema.whl" "$T/py"
cat > "$T/bin/asciinema" <<PY
#!/usr/bin/python3 -I
import sys
sys.path.insert(0, "$T/py")
from asciinema.__main__ import main
sys.exit(main())
PY
cat > "$T/bin/sudo" <<'SH'
#!/usr/bin/env bash
[ "$1" = -n ] && shift
[ "$1" = true ] && exit 0
[ "$1" = unshare ] || { echo "sudo stand-in: only unshare" >&2; exit 1; }
shift
args=(); skip=0
for a in "$@"; do
  if [ "$a" = setpriv ]; then skip=1; continue; fi
  if [ $skip = 1 ]; then case "$a" in --reuid=*|--regid=*|--init-groups) continue;; *) skip=0;; esac; fi
  args+=("$a")
done
exec unshare --user --map-current-user --keep-caps "${args[@]}"
SH
chmod +x "$T"/bin/*; export PATH="$T/bin:$PATH" LC_ALL=C.UTF-8
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/out/install.log 2>&1
(cd packages/contracts && bun run gen:go && bun run gen:api) > /work/out/gen.log 2>&1
(cd packages/contracts && bun run build) > /work/out/contracts.log 2>&1
(cd packages/dispatch && bun run build:web) > /work/out/web.log 2>&1
(cd packages/dispatch && bunx playwright install ffmpeg) > /work/out/pw.log 2>&1 || true
psql "$LEGION_TEST_PG_DSN" -v ON_ERROR_STOP=1 -q -c 'create database docs_walkthrough'
DATABASE_URL=$(python3 -I -c 'import os,urllib.parse as u
p=u.urlsplit(os.environ["LEGION_TEST_PG_DSN"]); print(u.urlunsplit(p._replace(path="/docs_walkthrough")))'); export DATABASE_URL
rc=0
bash docs/site/media/broker/walkthrough.sh > /work/out/record.log 2>&1 || rc=$?
tail -40 /work/out/record.log
cp -r docs/site/media/broker/walkthrough/raw /work/out/raw
for d in /tmp/legion-docs-broker.*/logs; do cp -r "$d" /work/out/rig-logs || true; done
if [ $rc = 0 ]; then
  (cd docs/site/media/broker/walkthrough && python3 build.py --check && python3 build.py) 2>&1 | tee /work/out/build.log || rc=$?
  cp docs/site/public/media/broker/walkthrough.* /work/out/ || true
fi
exit $rc
