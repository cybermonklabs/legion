"""input.py <routecalls.json> <out> [<file of files to leave>]: the input with this leave list in place of its own."""
import json, re, sys
text = re.sub(r',\n  "leave": \[.*?\]', "", open(sys.argv[1]).read(), flags=re.S)
if len(sys.argv) > 3:
    held = sorted({l.strip().removeprefix("packages/envoy/") for l in open(sys.argv[3]) if l.strip()})
    text = text.rstrip().removesuffix("}").rstrip() + ',\n  "leave": [\n' + ",\n".join(f'    "{f}"' for f in held) + "\n  ]\n}\n"
json.loads(text); open(sys.argv[2], "w").write(text)
