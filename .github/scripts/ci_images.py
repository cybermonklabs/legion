"""How this repository reads .github/ci-images.yaml: the grammar of a container image
reference, the repository a row names with Docker Hub's implicit `library/` written out, the
kind of row it is, the tag that kind and its digest give it, and, for a row this repository
builds, the hash of the whole recipe its image is built from.

Every image reader imports this module from the repository root. The builders stage the
run revision's reader outside their contexts, then run it over the built checkout's data.
build_outputs validates the manifest and the complete recipe before printing its six keys.
A registered image without a row has an empty digest for first publication.

The registration separates hashed build inputs from main-only publication identities.
recipe_sha256 defines the recipe for builders, rule 10 and pin-built. The publisher and
pin-built share row_tag and recipe_tag. pin-built also uses the registered signer through
publisher_identity and attestation_verify_args before changing any tracked consumer.
"""

import hashlib
import json
import re
import sys
from pathlib import Path, PurePosixPath
from typing import NamedTuple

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
# `built:` is an image this repository builds from its registered recipe and publishes from
# main through its registered entry workflow. A row carries exactly one of them.
UPSTREAM = "upstream"
BUILT = "built"


class BuiltImage(NamedTuple):
    """The recipe inputs, native platforms and main-only signer of one built image."""

    label: str
    platforms: tuple[str, ...]
    build_workflow: str
    helper: str
    entry: str
    signer: str


BUILT_IMAGES = {
    ".github/docker/browser.Dockerfile": BuiltImage(
        label="legion.browser-image.source-sha256",
        platforms=("linux/amd64",),
        build_workflow=".github/workflows/browser-image.yaml",
        helper=".github/scripts/browser-image.sh",
        entry=".github/workflows/browser-image-publish.yaml",
        signer=".github/workflows/browser-image-publish.yaml",
    ),
    ".github/pgvector-textsearch/pgvector-textsearch.Dockerfile": BuiltImage(
        label="legion.pgvector-textsearch-image.source-sha256",
        platforms=("linux/amd64", "linux/arm64"),
        build_workflow=".github/workflows/ci-image-build.yaml",
        helper=".github/scripts/pgvector-textsearch-image.sh",
        entry=".github/workflows/pgvector-textsearch-image-publish.yaml",
        signer=".github/workflows/ci-image-build.yaml",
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


def row_tag(kind: str, source: str, digest: str) -> str:
    """The tag the rule gives a row of that kind, source and digest. For a row the mirror
    copies: the upstream repository's last path element, then the upstream tag when the row
    names one, then the first eight hex characters of the digest. For a row this repository
    builds: the stem of the Dockerfile that builds it, which is its name without the
    .Dockerfile suffix, then those same eight characters.

    The publisher and the gate share this rule, so a tag the publisher writes cannot differ
    from the tag the gate requires. The eight characters keep one tag on one digest."""
    short = digest.partition(":")[2][:8]
    if kind == BUILT:
        # A repository path, so PurePosixPath and not Path: the separator is the one the row is
        # written with, whatever the reader's platform.
        return f"{PurePosixPath(source).stem}-{short}"
    _, path, carried, _ = upstream_parts(source)
    parts = [part for part in (path.rpartition("/")[2], carried, short) if part]
    return "-".join(parts)


def recipe_tag(dockerfile: str, recipe: str) -> str:
    """Locate main's image of a recipe; the tag alone is not proof of its provenance."""
    return f"{PurePosixPath(dockerfile).stem}-recipe-{recipe[:12]}"


def publisher_identity(dockerfile: str, repository: str) -> str:
    image = built_image(dockerfile)
    if image is None:
        raise ValueError(f"{dockerfile} is not a registered Dockerfile")
    return f"https://github.com/{repository}/{image.signer}@refs/heads/main"


def attestation_verify_args(
    dockerfile: str, registry: str, digest: str, repository: str
) -> tuple[str, ...]:
    """The same exact main-only trust policy for every registered image."""
    return (
        "attestation", "verify", f"oci://{registry}@{digest}",
        "--repo", repository,
        "--cert-identity", publisher_identity(dockerfile, repository),
        "--source-ref", "refs/heads/main", "--deny-self-hosted-runners",
    )


# ---------------------------------------------------------------- a built row's build recipe
def recipe_inputs(dockerfile: str) -> tuple[Path, ...]:
    """Files that decide the candidate: its context, build workflow and helper.

    The publisher entry and this module are trigger inputs, not hashed file inputs:
    changing who publishes an image does not change its bytes. The registered platform
    list is folded into recipe_sha256 separately.
    """
    source = Path(dockerfile)
    image = built_image(source.as_posix())
    if image is None:
        raise ValueError(f"{dockerfile} is not a registered Dockerfile")
    if not source.is_file():
        raise FileNotFoundError(f"{dockerfile} is not a file of this tree")
    return tuple(sorted(
        {path for path in source.parent.rglob("*") if path.is_file()}
        | {Path(image.build_workflow), Path(image.helper)},
        key=lambda path: path.as_posix(),
    ))


def recipe_sha256(dockerfile: str) -> str:
    """Hash the Dockerfile's path, native platforms, and every recipe input's path and bytes.

    Paths and file hashes are NUL-delimited, so adding or renaming a context file changes
    the recipe too. The Dockerfile's own path distinguishes two files in one context.
    Rule 10 executes the immutable base's own implementation over its own files when
    checking an edited recipe; head's implementation never hashes base's files.
    """
    source = Path(dockerfile)
    inputs = recipe_inputs(source.as_posix())
    image = built_image(source.as_posix())
    folded = hashlib.sha256()
    folded.update(source.as_posix().encode())
    folded.update(b"\0")
    folded.update(json.dumps(image.platforms).encode())
    folded.update(b"\0")
    for path in inputs:
        folded.update(path.as_posix().encode())
        folded.update(b"\0")
        folded.update(hashlib.sha256(path.read_bytes()).hexdigest().encode())
        folded.update(b"\0")
    return folded.hexdigest()


def build_outputs(dockerfile: str, context: str) -> None:
    """Write the build's row and recipe metadata as GitHub Actions step outputs."""
    import yaml

    dockerfile, context = Path(dockerfile).as_posix(), Path(context).as_posix()
    image = built_image(dockerfile)
    if image is None:
        raise SystemExit(f"::error::{dockerfile} is not a Dockerfile registered in BUILT_IMAGES")
    if context != Path(dockerfile).parent.as_posix():
        raise SystemExit(f"::error::{context} must be the directory containing {dockerfile}")
    images = Path(".github/ci-images.yaml")
    try:
        document = yaml.safe_load(images.read_text())
    except (OSError, UnicodeError, yaml.YAMLError) as error:
        raise SystemExit(f"::error file={images}::Cannot read {images} as YAML: {error}")
    if not isinstance(document, dict):
        raise SystemExit(f"::error file={images}::{images} must map registry and images fields.")
    registry = document.get("registry")
    reference = split_reference(registry) if isinstance(registry, str) else None
    if reference is None or reference[2] or reference[3]:
        raise SystemExit(
            f"::error file={images}::registry must name a nonempty repository without a tag or digest."
        )
    entries = document.get("images")
    if not isinstance(entries, list):
        raise SystemExit(f"::error file={images}::images must be a list of image rows.")
    rows = []
    for number, row in enumerate(entries, 1):
        kind = row_kind(row)
        if kind is None:
            raise SystemExit(
                f"::error file={images}::images row {number} must name one nonempty built or upstream field."
            )
        if kind[0] == BUILT and Path(kind[1]) == Path(dockerfile):
            rows.append(row)
    if len(rows) > 1:
        raise SystemExit(f"::error file={images}::{len(rows)} rows are built from {dockerfile}. Leave one row.")
    digest = ""
    if rows:
        digest = rows[0].get("digest")
        if not isinstance(digest, str) or not DIGEST.fullmatch(digest):
            raise SystemExit(
                f"::error file={images}::digest for {dockerfile} must be sha256: and 64 lowercase hex characters."
            )
    try:
        source = recipe_sha256(dockerfile)
    except OSError as error:
        if isinstance(error, FileNotFoundError) and error.filename in (image.build_workflow, image.helper):
            raise SystemExit(
                f"::error::Missing required build input {error.filename}. "
                "If the built head predates it, merge main before building."
            )
        raise SystemExit(f"::error::Cannot read the build recipe: {error}")
    # The first push publishes without a row. Validate and hash before writing any output.
    print(f"registry={registry}")
    print(f"digest={digest}")
    print(f"label={image.label}")
    print(f"platforms={json.dumps(image.platforms)}")
    print(f"image-key={Path(dockerfile).stem}")
    print(f"source={source}")


if __name__ == "__main__":
    if len(sys.argv) != 3:
        raise SystemExit("usage: ci_images.py <dockerfile> <context>")
    build_outputs(*sys.argv[1:])
