import sys
from pathlib import Path
from xml.etree import ElementTree as ET

COUNTS = ("tests", "failures", "skipped", "errors")


def join(output, reports):
    joined = ET.Element("testsuites")
    totals = dict.fromkeys(COUNTS, 0)
    seconds = 0.0
    status = 0 if reports else 1
    for report in reports:
        try:
            root = ET.parse(report).getroot()
            if root.tag != "testsuites":
                raise ValueError(f"the root is <{root.tag}>, not <testsuites>")
        except (OSError, ValueError, ET.ParseError) as error:
            print(f"junit join: {report}: {error}", file=sys.stderr)
            status = 1
            continue
        for name in COUNTS:
            totals[name] += int(root.get(name, "0"))
        seconds += float(root.get("time", "0"))
        joined.extend(root.findall("testsuite"))
    for name, value in totals.items():
        joined.set(name, str(value))
    joined.set("time", f"{seconds:.3f}")
    ET.ElementTree(joined).write(output, encoding="utf-8", xml_declaration=True)
    return status


if __name__ == "__main__":
    sys.exit(join(Path(sys.argv[1]), [Path(report) for report in sys.argv[2:]]))
