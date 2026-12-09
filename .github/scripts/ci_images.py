"""How this repository reads .github/ci-images.yaml: the grammar of a container image
reference, the repository a row names with Docker Hub's implicit `library/` written out, the
kind of row it is, the tag that kind and its digest give it, and, for a row this repository
builds, the hash of the whole recipe its image is built from and the tag that names main's image
of that recipe.

check-ci-images.sh, mirror-ci-images.sh, check-bun-version.sh, check-playwright-version.sh,
browser-image.sh and the `row` and `export` steps of .github/workflows/browser-image.yaml
import it from the repository they work on. They run
`PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3` from that repository's root.
The workflow's `row` step and the native helper hash the build recipe with recipe_sha256.
Rule 10 reads that hash from the pinned image's label.
The `export` step takes the exported image's tags from row_tag and recipe_tag.
The gate and the copy must read a row the same way.
A library/golang row only the gate recognizes would escape the copy's Go check.
A row one reader counts as built and another as copied would be copied from a Dockerfile.
"""

import hashlib
import json
import re
import sys
from pathlib import Path, PurePosixPath
from typing import NamedTuple

import yaml

# ---------------------------------------------------------------- reference grammar
HOST = re.compile(r"[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?(?::[0-9]+)?")
COMPONENT = re.compile(r"[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*")
TAG = re.compile(r"[A-Za-z0-9_][A-Za-z0-9._-]{0,127}")
DIGEST = re.compile(r"sha256:[0-9a-f]{64}")
# The host spellings of Docker Hub, where a repository of one path element is under `library/`.
DOCKER_HUB_HOSTS = {"", "docker.io", "index.docker.io", "registry-1.docker.io"}


def split_reference(text: str) -> tuple[str, str, str, str] | None:
    if not text or any(character.isspace() for character in text) or "//" in text:
        return None
    body, at, digest = text.partition("@")
    if at and not DIGEST.fullmatch(digest):
        return None
    head, slash, last = body.rpartition("/")
    name, tag = body, ""
    if ":" in last:
        base, _, tag = last.partition(":")
        name = head + slash + base
        if not TAG.fullmatch(tag):
            return None
    parts = name.split("/")
    host = ""
    if len(parts) > 1 and ("." in parts[0] or ":" in parts[0] or parts[0] == "localhost"):
        host, parts = parts[0], parts[1:]
        if not HOST.fullmatch(host):
            return None
    if not parts or not all(COMPONENT.fullmatch(part) for part in parts):
        return None
    return host, "/".join(parts), tag, digest


def upstream_parts(upstream: str) -> tuple[str, str, str, str]:
    """(host, path, tag, digest) of a row's upstream, each "" where the reference carries none.

    `path` carries Docker Hub's implicit `library/`, which a reference may leave out:
    docker.io/golang and docker.io/library/golang are one image, and a rule that compared the
    text of the row would read the first as a repository no pin of this repository names. Every
    rule that compares a row's repository reads it from here, so both spellings answer alike."""
    host, path, tag, digest = split_reference(upstream) or ("", "", "", "")
    if path and host in DOCKER_HUB_HOSTS and "/" not in path:
        path = f"library/{path}"
    return host, path, tag, digest


# ---------------------------------------------------------------- a row's kind, and its tag
# The two kinds of row, each saying where the row's bytes came from: a row carrying `upstream:`
# is a copy .github/scripts/mirror-ci-images.sh makes with `crane copy`, and a row carrying
# `built:` is an image this repository builds from the Dockerfile that key names, which
# its registered workflow builds and its main-only publisher publishes.
# A row carries exactly one of them.
UPSTREAM = "upstream"
BUILT = "built"


class BuiltImage(NamedTuple):
    """A Dockerfile's row: the image label its build writes the recipe hash into, and the
    platforms the image is built for, each on a runner of its own architecture."""

    label: str
    platforms: tuple[str, ...]
    workflow: str


# Each registered Dockerfile, its recipe label and the platforms the row must run on.
BUILT_WORKFLOW = ".github/workflows/ci-image-build.yaml"
BUILT_IMAGES = {
    ".github/docker/browser.Dockerfile": BuiltImage(
        "legion.browser-image.source-sha256", ("linux/amd64",),
        ".github/workflows/browser-image.yaml",
    ),
    ".github/pgvector-textsearch/pgvector-textsearch.Dockerfile": BuiltImage(
        "legion.pgvector-textsearch-image.source-sha256", ("linux/amd64", "linux/arm64"),
        BUILT_WORKFLOW,
    ),
}


def built_image(source: str) -> BuiltImage | None:
    return BUILT_IMAGES.get(Path(source).as_posix())


def row_kind(row: object) -> tuple[str, str] | None:
    """(kind, source) of a row: UPSTREAM and the reference it is copied from, or BUILT and the
    Dockerfile it is built from, each stripped of the space around it. None for a row that says
    neither: one that is not a mapping, one carrying both keys or neither, and one whose key is
    not a non-empty string.

    Every reader of a row's kind reads it here, because a row one reader counts as built and
    another as copied escapes a rule: the copy would ask `crane copy` for a Dockerfile, or a
    gate would read a Playwright release out of an upstream tag a built row has not got. Which
    of those shapes a None row is remains check-ci-images.sh's to say, in the message its rule 1
    prints; every other reader only needs the kind it got."""
    if not isinstance(row, dict):
        return None
    upstream, built = row.get(UPSTREAM), row.get(BUILT)
    if (upstream is None) == (built is None):
        return None
    kind, value = (BUILT, built) if built is not None else (UPSTREAM, upstream)
    if not isinstance(value, str) or not value.strip():
        return None
    return kind, value.strip()


def built_rows(rows: list, dockerfile: str) -> list[dict]:
    """The built rows naming this Dockerfile, including path-equivalent spellings."""
    source = Path(dockerfile)
    return [
        row for row in rows
        if (kind := row_kind(row)) and kind[0] == BUILT and Path(kind[1]) == source
    ]


def row_tag(kind: str, source: str, digest: str) -> str:
    """The tag the rule gives a row of that kind, source and digest. For a row the mirror
    copies: the upstream repository's last path element, then the upstream tag when the row
    names one, then the first eight hex characters of the digest. For a row this repository
    builds: the stem of the Dockerfile that builds it, which is its name without the
    .Dockerfile suffix, then those same eight characters.

    The rule is here and not in its gate because the build writes the tag and the gate holds the
    row to it: .github/workflows/browser-image.yaml's export step computes the tag
    .github/workflows/browser-image-publish.yaml pushes, and check-ci-images.sh refuses a row
    whose tag is not what this returns, so a second copy of the rule would be a tag the build
    writes and the gate refuses. The eight characters are what keep one tag on one digest."""
    short = digest.partition(":")[2][:8]
    if kind == BUILT:
        # A repository path, so PurePosixPath and not Path: the separator is the one the row is
        # written with, whatever the reader's platform.
        return f"{PurePosixPath(source).stem}-{short}"
    _, path, carried, _ = upstream_parts(source)
    parts = [part for part in (path.rpartition("/")[2], carried, short) if part]
    return "-".join(parts)


def recipe_tag(dockerfile: str, recipe: str) -> str:
    """The second tag .github/workflows/browser-image-publish.yaml pushes the image main built
    under: the stem of the build's own file name, the word recipe, then the first twelve hex
    characters of the recipe's sha256 (recipe_sha256). .github/scripts/mirror-ci-images.sh
    pin-built reads it to find main's image of the recipe a tree holds, so a tree alone names the
    image to pin. It is a pointer and not a proof: any writer of the package can move a tag, so
    pin-built checks the image's label and its attestation before it pins the digest."""
    return f"{PurePosixPath(dockerfile).stem}-recipe-{recipe[:12]}"


# ---------------------------------------------------------------- a built row's build recipe
BUILD_WORKFLOW = ".github/workflows/browser-image.yaml"
BUILD_HELPER = ".github/scripts/browser-image.sh"
SOURCE_LABEL = "legion.browser-image.source-sha256"
# These paths also delimit the historical recipe that rule 10 extracts.
PREPARATION_PATHS = (
    ".github/ci-tools.yaml",
    "tools/go.mod",
    "tools/bazelci/cmd/browser-inputs",
    "tools/bazelci/pins",
)


def preparation_sources() -> list[Path]:
    """The module and non-test Go sources compiled by browser-inputs."""
    sources = [Path("tools/go.mod")]
    for directory in PREPARATION_PATHS[2:]:
        package = sorted(
            path for path in Path(directory).rglob("*.go")
            if not path.name.endswith("_test.go") and path.is_file()
        )
        if not package:
            raise FileNotFoundError(f"{directory} holds no preparation Go source")
        sources.extend(package)
    return sources


def preparation_key_row() -> bytes:
    """The first pgdg-key row, as browser-inputs reads it through pins.ParseRows.

    check-ci-tools.sh holds the manifest's YAML fields to that line reader.
    Other tool rows and the moving image output pin are not recipe inputs.
    """
    path = Path(".github/ci-tools.yaml")
    document = yaml.safe_load(path.read_text())
    for row in document.get("pins", []):
        if row.get("name") == "pgdg-key":
            return json.dumps(row, sort_keys=True, separators=(",", ":")).encode()
    raise ValueError(f"{path} holds no pgdg-key preparation row")


def recipe_sha256(dockerfile: str, workflow: str) -> str:
    """The sha256 of the whole recipe a `built:` row's image is built from: the Dockerfile's own
    path, every file of the build context directory, which is the directory that Dockerfile sits
    in and the registered workflow. The browser recipe also includes BUILD_HELPER's shared
    build/probe code. Both registered images include the preparation command's module, non-test
    Go sources and pgdg-key tool row; PostgreSQL also includes its native platform list.
    All paths are relative to the repository root, where every reader runs.

    Context files are folded in path order, followed by the workflow, helper and preparation.
    Each file contributes its path and the sha256 of its bytes, separated by NULs.
    A byte edit, addition or rename therefore changes the recipe hash.

    The Dockerfile's path is folded in ahead of them because the context is the directory and
    not the file: two rows naming two Dockerfiles of one directory read the same files, so
    without that path they would hash alike, and a row built from the other file of
    .github/docker would carry the hash the browser image's own label holds — rule 10 of
    .github/scripts/check-ci-images.sh would pass it on that label, and rule 8, which refuses
    such a row in lint because rule 10 refuses it over the network, would be resting on a
    refusal that never came. The build is told which file to build (the build step's `file:`),
    so that name is as much of the recipe as the bytes it names.

    Each part decides the build or its loaded-image proof. The shared helper is outside the
    context, but changing its build arguments or probe must change the recipe label too.
    Rule 10 extracts it with the base's recipe and runs that base's own hash rule.
    Preparation runs outside Docker's context, but its lock (already in that context), Go
    command, imported pins package, tools/go.mod and pgdg-key row decide the mounted inputs.
    Hash all non-test Go files so adding a compiled source changes the recipe too.
    Only the pgdg-key row of ci-tools.yaml is read: an unrelated tool bump changes no
    preparation input. Never read ci-images.yaml here, since pinning the output must not
    change the recipe that produced it.
    The Dockerfile and every other context file matter because the build reads them: a `COPY` takes a context
    file into the image, and a context file no `COPY` names today is one the next edit of the
    Dockerfile can name. The workflow matters because the build is more than its Dockerfile: its
    `labels:`, `outputs:`, `platforms:`, `provenance:` and build-args, the pin of the action
    that runs the build and the pin of the BuildKit image it runs in each decide what the push
    leaves in the package while no file of the context has moved.

    The reusable workflow and native helper stamp this hash into the image as the
    legion.browser-image.source-sha256 label.
    Rule 10 of .github/scripts/check-ci-images.sh compares that label with this hash.
    .github/scripts/mirror-ci-images.sh pin-built uses it to find and check main's image.
    These readers share the rule so the build cannot make an image its own gate refuses,
    or the gate accept an image built from something else.
    Rule 10 also runs the base commit's own copy of this function over that commit's recipe.
    Changing the hash rule therefore changes the recipe even when its other files stay unchanged.
    A tree holding no such Dockerfile raises rather than hashing what is there: the walk of a
    directory that is not there yields nothing, and the hash of nothing is a perfectly good
    hash of the wrong recipe."""
    source = Path(dockerfile)
    if not source.is_file():
        raise FileNotFoundError(
            f"{dockerfile} is not a file of this tree, so there is no build recipe to hash"
        )
    context = sorted(
        (path for path in source.parent.rglob("*") if path.is_file()),
        key=lambda path: path.as_posix(),
    )
    folded = hashlib.sha256()
    # Which file of the context the build builds, before the files themselves, closed by a NUL
    # like each of them: no path can hold one, so no pair of recipes folds to the same bytes.
    folded.update(source.as_posix().encode())
    folded.update(b"\0")
    image = built_image(dockerfile)
    browser = source.as_posix() == ".github/docker/browser.Dockerfile"
    if image is not None and not browser:
        # Preserve the multi-platform recipe's platform prefix before folding its inputs.
        folded.update(json.dumps(image.platforms).encode())
        folded.update(b"\0")
    inputs = (*context, Path(workflow))
    if browser:
        inputs += (Path(BUILD_HELPER),)
    if image is not None:
        inputs += (*preparation_sources(),)
    for path in inputs:
        # Fold both path and content so a rename changes the recipe too.
        folded.update(path.as_posix().encode())
        folded.update(b"\0")
        folded.update(hashlib.sha256(path.read_bytes()).hexdigest().encode())
        folded.update(b"\0")
    if image is not None:
        folded.update(b".github/ci-tools.yaml" b"#pgdg-key\0")
        folded.update(hashlib.sha256(preparation_key_row()).hexdigest().encode())
        folded.update(b"\0")
    return folded.hexdigest()


def build_outputs(dockerfile: str, context: str) -> None:
    """Write the build's row and recipe metadata as GitHub Actions step outputs."""
    image = BUILT_IMAGES.get(dockerfile)
    if image is None:
        raise SystemExit(f"::error::{dockerfile} is not a Dockerfile registered in BUILT_IMAGES")
    if context != Path(dockerfile).parent.as_posix():
        raise SystemExit(f"::error::{context} must be the directory containing {dockerfile}")
    images = Path(".github/ci-images.yaml")
    document = yaml.safe_load(images.read_text())
    rows = [
        row for row in document["images"]
        if (kind := row_kind(row)) and kind[0] == BUILT and Path(kind[1]) == Path(dockerfile)
    ]
    if len(rows) > 1:
        raise SystemExit(f"::error file={images}::{len(rows)} rows are built from {dockerfile}. Leave one row.")
    # The first push publishes without a row. A later push records the digest it printed.
    print(f"registry={document['registry']}")
    print(f"digest={rows[0]['digest'] if rows else ''}")
    print(f"label={image.label}")
    print(f"platforms={json.dumps(image.platforms)}")
    print(f"image-key={Path(dockerfile).stem}")
    print(f"source={recipe_sha256(dockerfile, image.workflow)}")


if __name__ == "__main__":
    if len(sys.argv) != 3:
        raise SystemExit("usage: ci_images.py <dockerfile> <context>")
    build_outputs(*sys.argv[1:])
