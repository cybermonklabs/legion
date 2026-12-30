"""Write JSON as the repository's formatter lays it out, at 120 columns. usage: python3 -I format-json.py <in> <out>"""
import json
import sys

WIDTH = 120


def inline(v):
    if isinstance(v, dict):
        return "{ " + ", ".join(f"{json.dumps(k)}: {inline(x)}" for k, x in v.items()) + " }" if v else "{}"
    if isinstance(v, list):
        return "[" + ", ".join(map(inline, v)) + "]"
    return json.dumps(v, ensure_ascii=False)


def forced(v):
    if isinstance(v, list):
        return len(v) > 1 and all(isinstance(x, (dict, list)) and len(x) > 1 for x in v) or any(map(forced, v))
    return isinstance(v, dict) and any(map(forced, v.values()))


def render(v, indent, used):
    text = inline(v)
    if not isinstance(v, (dict, list)) or not v or not forced(v) and used + len(text) <= WIDTH:
        return text
    pad = "  " * (indent + 1)
    if isinstance(v, dict):
        rows = [f"{json.dumps(k)}: " + render(x, indent + 1, len(pad) + len(json.dumps(k)) + 3) for k, x in v.items()]
        return "{\n" + ",\n".join(pad + r for r in rows) + "\n" + "  " * indent + "}"
    return "[\n" + ",\n".join(pad + render(x, indent + 1, len(pad) + 1) for x in v) + "\n" + "  " * indent + "]"


json_in, json_out = sys.argv[1:]
value = json.load(open(json_in))
open(json_out, "w").write(render(value, 0, 0) + "\n")
