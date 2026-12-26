#!/usr/bin/env bash
# What bazel/go/vet_tag_matrix.py decides, and what it refuses: the sets a module's files ask for
# on each platform a vet checks, the tags the go command supplies itself, and a constraint naming
# a built-in the reading cannot decide, which it refuses by the words of the constraint rather
# than by what an evaluation of it would reach.
set -euo pipefail
script_dir=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
status=0

check() { # <name> <expected> <actual>
  if [ "$2" = "$3" ]; then
    echo "ok: $1"
  else
    echo "FAIL: $1" >&2
    echo "  expected: $2" >&2
    echo "  actual:   $3" >&2
    status=1
  fi
}

matrix() { # <module dir> <declared tags, comma separated> -> the sets, one per line
  python3 - "$script_dir/vet_tag_matrix.py" "$1" "$2" <<'PY'
import json, subprocess, sys
from pathlib import Path
script, module, tags = sys.argv[1:4]
files = sorted(str(path) for path in Path(module).glob("*.go"))
request = {module: {"tags": [tag for tag in tags.split(",") if tag], "files": files,
                    "platforms": [["linux", "amd64"], ["linux", "arm64"], ["darwin", "arm64"]],
                    "release": 27}}
Path(module + "/request.json").write_text(json.dumps(request))
done = subprocess.run([sys.executable, script, module + "/request.json"],
                      capture_output=True, text=True)
if done.returncode != 0:
    print("REFUSED: " + done.stderr.strip().splitlines()[-1])
    raise SystemExit(0)
print("\n".join(s or "(none)" for s in json.loads(done.stdout)[module]))
PY
}

# A file that needs a tag off, and one that needs it on while another is off, each want a set.
one=$work/one
mkdir -p "$one"
printf '//go:build reviewtag\n\npackage x\n' > "$one/enabled.go"
printf '//go:build !smoke\n\npackage x\n' > "$one/alpha.go"
printf '//go:build smoke && !testhooks\n\npackage x\n' > "$one/beta.go"
check "a module whose files disagree about which tag is off gets a set for each" \
  "reviewtag,smoke,testhooks
reviewtag,testhooks
reviewtag,smoke" \
  "$(matrix "$one" reviewtag,smoke,testhooks)"

# Go's own architecture tag decides the Linux build, so the file still wants its set.
two=$work/two
mkdir -p "$two"
printf '//go:build reviewtag\n\npackage x\n' > "$two/enabled.go"
printf '//go:build (amd64.v1 && smoke && !testhooks) || darwin\n\npackage x\n' > "$two/beta.go"
check "an architecture feature tag is read at its default" \
  "reviewtag,smoke,testhooks
reviewtag,smoke" \
  "$(matrix "$two" reviewtag,smoke,testhooks)"

# go1.0 is no release of the go command, and a release above the pinned one is not reached.
three=$work/three
mkdir -p "$three"
printf '//go:build go1.0 || !smoke\n\npackage x\n' > "$three/old.go"
printf '//go:build go1.99 || !smoke\n\npackage x\n' > "$three/new.go"
printf '//go:build go1.27 && smoke\n\npackage x\n' > "$three/pinned.go"
check "go1.0 and a release above the pin are off, the pinned release is on" \
  "smoke
(none)" \
  "$(matrix "$three" smoke)"

# A constraint naming a built-in the reading cannot decide is refused, even where the first term
# of an or settles it on every platform checked.
four=$work/four
mkdir -p "$four"
printf '//go:build linux || goexperiment.regabiargs\n\npackage x\n' > "$four/short.go"
check "an undecidable built-in is refused by the words of the constraint" \
  "REFUSED: vet_tag_matrix.py: a Go file of $four has a build constraint naming \`goexperiment.regabiargs\`, which the go command settles and this reading does not model. Add it to bazel/go/vet_tag_matrix.py (ARCHITECTURE_FEATURES or _name_value) so a vet set can be derived for it." \
  "$(matrix "$four" smoke)"

# A plain name no package declares is a tag the vet does not pass, not a refusal.
five=$work/five
mkdir -p "$five"
printf '//go:build undeclaredtag\n\npackage x\n' > "$five/hidden.go"
check "a tag no package declares asks for no set and is no refusal" \
  "(none)" \
  "$(matrix "$five" "")"

exit "$status"
