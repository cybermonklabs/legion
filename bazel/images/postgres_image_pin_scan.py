"""Find PostgreSQL image references by content in the files passed by Bazel."""

import argparse
from pathlib import Path
import re

REGISTRY = rb"(?:[A-Za-z0-9][A-Za-z0-9.-]*\.[A-Za-z0-9.-]+(?::[0-9]+)?|[A-Za-z0-9][A-Za-z0-9.-]*:[0-9]+)"
REPOSITORY = rb"(?:" + REGISTRY + rb"/)?(?:[a-z0-9][a-z0-9._-]*/)*[a-z0-9][a-z0-9._-]*"
TAG = rb"[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}"
DIGEST = rb"sha256:[0-9a-f]{64}"
START = rb"(?:(?<![A-Za-z0-9_./:-])|(?<=:-))"
DIGEST_REF = re.compile(START + rb"(" + REPOSITORY + rb")(?::" + TAG + rb")?@(" + DIGEST + rb")(?![A-Za-z0-9_])")
TAG_REF = re.compile(START + rb"(" + REPOSITORY + rb"):(" + TAG + rb")(?![A-Za-z0-9_.@/:-])")
UNTAGGED_IMAGE = re.compile(
    rb"^[ \t]*(?:FROM\s+(?:--[A-Za-z0-9-]+(?:=\S*)?\s+)*|(?:-\s+)?image\s*:\s*)['\"]?(" + REPOSITORY + rb")(?=['\"]?(?:\s|$))"
)
POSTGRES = re.compile(rb"(?<![a-z0-9])(?:postgres(?:ql)?|pgvector|postgis|timescale(?:db)?)(?![a-z0-9])", re.I)
POSTGRES_REPOSITORY = re.compile(rb"(?:^|[/_-])(?:postgres(?:ql)?|pgvector|postgis|timescale(?:db)?)(?=$|[/_-])")
POSTGRES_CONTEXT = re.compile(
    rb"(?:(?<![A-Za-z0-9])|(?<=[a-z0-9])(?=[A-Z]))"
    rb"(?i:postgres(?:ql)?|pgvector|postgis|timescale(?:db)?|pg_?image|pg_textsearch|pg_major|pg_version)"
    rb"(?:(?![A-Za-z0-9])|(?<=[a-z])(?=[A-Z]))"
)
SHORT_IMAGE_CONTEXT = re.compile(rb"\b(?:FROM\s+|docker\b.*\s(?:run|pull)\s+|image\s*[:=]\s*['\"]?)", re.I)
IMAGE_ASSIGNMENT = re.compile(rb"\b(?:(?:pg|postgres)_)?image\s*[:=]\s*['\"]?\Z", re.I)
SHORT_POSTGRES_TAG = re.compile(rb"(?:[0-9][A-Za-z0-9_.-]*|latest|alpine|bookworm|trixie|bullseye)\Z")
PULL = re.compile(rb"^[ \t]*oci\.pull\(\s*\n(.*?)^[ \t]*\)", re.M | re.S)
PULL_FIELD = re.compile(rb'^\s*(name|image|digest|tag)\s*=\s*"([^"\r\n]+)"', re.M)
COMMENT = re.compile(rb"^[ \t]*(?:#|//|/\*|\*(?:[ \t]|$)|--(?:[ \t]|$)|<!--)")
LIST_ITEM = re.compile(rb"^[ \t]*-(?:[ \t]|$)")
KEY_LINE = re.compile(rb"^[ \t]*[\"']?[A-Za-z0-9_.-]+[\"']?[ \t]*:(?:[ \t]|$)")
BLOCK_KEY = re.compile(rb"^[ \t]*(?:-[ \t]+)?[\"']?[A-Za-z0-9_.-]+[\"']?[ \t]*:[ \t]*(?:#.*)?$")
NAME_KEY = re.compile(rb"^[ \t]*(?:-[ \t]+)?[\"']?(?:name|container_name|hostname)[\"']?[ \t]*:")
CONTINUED = re.compile(rb"(?:\\|=|\()[ \t]*$")
OPENER = re.compile(rb"(?<![)\s])[ \t]*[{\[][ \t]*$")
KNOWN_DIGESTS = {
    b"048540b656e8e83a6928b2db38410ab1662b3ea1932c9f235363ae14c2f551de",
    b"5fdc1141dfb12f51370968bac78576cf0af38fbc10435bef65e4454328452e81",
    b"9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442",
    b"2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11",
    b"6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6",
    b"979bccfde35445db618c65107d27d08c6c21339d8dc3ad4c830c6633947be0e4",
    b"4327b9fd295502f326f44153a1045a7170ddbfffed1c3829798328556cfd09e2",
    b"84962f84a57fd2e6333de040999ad81cb6497e10bbf428579955fec06c5db325",
    b"266d3c257594e195b309ae9d1805e54c788f1d7b375f56bf6c367aac6c917e7b",
}


def indent(line):
    return len(line) - len(line.lstrip(b" \t"))


def block(lines, start, stop):
    depth = indent(lines[start])
    end = start + 1
    while end < min(stop, len(lines)) and (not lines[end].strip() or COMMENT.match(lines[end]) or indent(lines[end]) > depth):
        end += 1
    return list(range(start, end))


def comments_above(lines, index):
    start = index
    while start > 0 and COMMENT.match(lines[start - 1]):
        start -= 1
    return list(range(start, index))


def continued_above(lines, index):
    start = index
    while start > 0 and index - start < 10 and CONTINUED.search(lines[start - 1]):
        start -= 1
    return list(range(start, index))


def key_depth(line):
    return len(line) - len(line.lstrip(b" \t-"))


def names(lines, start, depth):
    return [number for number in block(lines, start, len(lines)) if key_depth(lines[number]) == depth and NAME_KEY.match(lines[number])]


def header(lines, index):
    depth = indent(lines[index])
    for above in range(index - 1, -1, -1):
        line = lines[above]
        if line.strip() and not COMMENT.match(line) and indent(line) < depth:
            return above
    return None


def declaration(lines, index):
    """The text of the declaration that holds line index: the line, the comment lines directly above it and the
    lines it continues (a line above that ends with a backslash, an equals sign or an open parenthesis); when the
    line opens a YAML list item, the item's lines; when the line is a key of a mapping, list item or literal, the
    line that opens it with the comment lines above that line. Lines of the item or block count only within two
    lines of index, apart from its name keys (name, container_name, hostname), which count wherever they are."""
    numbers = comments_above(lines, index) + continued_above(lines, index) + [index]
    line = lines[index]
    stop = index + 3
    if LIST_ITEM.match(line):
        numbers += block(lines, index, stop) + names(lines, index, key_depth(line))
    elif KEY_LINE.match(line):
        parent = header(lines, index)
        if parent is not None and (BLOCK_KEY.match(lines[parent]) or LIST_ITEM.match(lines[parent]) or OPENER.search(lines[parent])):
            near = [number for number in block(lines, parent, stop) if number >= index - 2]
            numbers += comments_above(lines, parent) + [parent] + near + names(lines, parent, indent(line))
    return b"\n".join(lines[number] for number in sorted(set(numbers)))


def references(content):
    for pull in PULL.finditer(content):
        fields = dict(PULL_FIELD.findall(pull[1]))
        name, image, digest, tag = (fields.get(key, b"") for key in (b"name", b"image", b"digest", b"tag"))
        if not re.fullmatch(REPOSITORY, image):
            continue
        line = content.count(b"\n", 0, pull.start(1)) + 1
        named = POSTGRES.search(name) or POSTGRES.search(image)
        if re.fullmatch(DIGEST, digest):
            if name == b"ci_pgvector_textsearch":
                yield line, image + b"@" + digest, "owner"
            else:
                yield line, image + b"@" + digest, "postgres" if named or digest[7:] in KNOWN_DIGESTS else "digest"
        elif named and re.fullmatch(TAG, tag):
            yield line, image + b":" + tag, "postgres"

    lines = content.split(b"\n")
    for index, line in enumerate(lines):
        if b"@sha256:" in line:
            context = declaration(lines, index)
            for match in DIGEST_REF.finditer(line):
                is_postgres = match[2][7:] in KNOWN_DIGESTS or POSTGRES_CONTEXT.search(context)
                yield index + 1, match[0], "postgres" if is_postgres else "digest"
        untagged = UNTAGGED_IMAGE.match(line)
        if untagged and POSTGRES_REPOSITORY.search(untagged[1]):
            yield index + 1, untagged[1], "postgres"
        if b":" not in line or not (b"image" in line.lower() or POSTGRES.search(line)):
            continue
        for match in TAG_REF.finditer(line):
            repository, tag = match.groups()
            named_tag = b"/" in repository and POSTGRES.search(tag)
            named_repository = POSTGRES_REPOSITORY.search(repository) and (
                b"/" in repository
                or SHORT_POSTGRES_TAG.fullmatch(tag)
                or SHORT_IMAGE_CONTEXT.search(line[:match.start()])
            )
            contextual_tag = IMAGE_ASSIGNMENT.search(line[:match.start()]) and POSTGRES_CONTEXT.search(declaration(lines, index))
            if named_tag or named_repository or contextual_tag:
                yield index + 1, match[0], "postgres"


def main():
    parser = argparse.ArgumentParser(fromfile_prefix_chars="@")
    parser.add_argument("output", type=Path)
    parser.add_argument("files", nargs="+", type=Path)
    args = parser.parse_args()
    with args.output.open("w", encoding="utf-8") as out:
        for path in sorted(set(args.files)):
            content = path.read_bytes()
            lower = content.lower()
            if not any(marker in lower for marker in (b"@sha256:", b"oci.pull(", b"postgres", b"pgvector", b"postgis", b"timescale", b"pg_")):
                continue
            for line, reference, kind in sorted(references(content)):
                print(path, line, reference.decode("ascii"), kind, sep="\t", file=out)


if __name__ == "__main__":
    main()
