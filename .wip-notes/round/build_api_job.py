"""build_api_job.py <controls dir> <names file> <out>: the api Job script with each control's patch
and controls.tsv written to /work/tmp/controls first, and the named tests in place of __NAMES__."""
import pathlib
import sys

controls, names, out = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2]), pathlib.Path(sys.argv[3])
body = pathlib.Path("/legion/scratch/tmp/i7284/jobs/api-r10.sh").read_text()
head = ["mkdir -p /work/tmp/controls"]
for path in sorted(controls.glob("*.patch")) + [controls / "controls.tsv"]:
    text = path.read_text()
    assert "CONTROL_EOF" not in text
    head.append(f"cat > /work/tmp/controls/{path.name} <<'CONTROL_EOF'\n{text.rstrip(chr(10))}\nCONTROL_EOF")
joined = "|".join(n.strip() for n in names.read_text().split() if n.strip())
script = body.replace("set -uo pipefail\n", "set -uo pipefail\n" + "\n".join(head) + "\n", 1).replace("__NAMES__", joined)
out.write_text(script)
print(out, len(script), "bytes")
