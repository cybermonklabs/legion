"""Quint's release pins the Rust evaluator and Apalache it looks for.

Read QUINT_EVALUATOR_VERSION in dist/src/rust/binaryManager.js and
DEFAULT_APALACHE_VERSION_TAG in dist/src/apalache.js when raising Quint.
Quint downloads either tool without a checksum if that version is missing.
"""

from pathlib import Path
import sys


QUINT = "0.35.0"
EVALUATOR = "0.8.0"
APALACHE = "0.62.4"
ROW_VERSIONS = {
    "quint": QUINT,
    "quint-aarch64": QUINT,
    "quint-evaluator": EVALUATOR,
    "quint-evaluator-aarch64": EVALUATOR,
    "apalache": APALACHE,
}


def bundle_problems(rows_by_name, pairing_file):
    """Yield the row name and diagnostic for each missing or mismatched pin."""
    for name, expected in ROW_VERSIONS.items():
        if name not in rows_by_name:
            yield name, f"the {name} row is missing, but {pairing_file} requires version {expected}"
        else:
            version = rows_by_name[name].get("version")
            if version != expected:
                yield name, f"the {name} row's version is {version!r}, but {pairing_file} pins {expected}"


def main(manifest):
    import yaml

    pairing_file = Path(__file__)
    try:
        document = yaml.safe_load(manifest.read_text(encoding="utf-8"))
        rows_by_name = {row["name"]: row for row in document["tools"]}
    except (OSError, ValueError, yaml.YAMLError, KeyError, TypeError) as error:
        print(f"install-model-tools: cannot check {manifest} against {pairing_file}: {error}", file=sys.stderr)
        return 1
    problems = list(bundle_problems(rows_by_name, pairing_file))
    for _, message in problems:
        print(f"install-model-tools: {manifest}: {message}", file=sys.stderr)
    return int(bool(problems))


if __name__ == "__main__":
    sys.exit(main(Path(sys.argv[1])))
