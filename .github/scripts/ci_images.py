"""How this repository reads .github/ci-images.yaml: the grammar of a container image
reference, the repository a row names with Docker Hub's implicit `library/` written out, the
kind of row it is, the tag that kind and its digest give it, and, for a row this repository
builds, the hash of the whole recipe its image is built from and the attestation that may vouch
for a digest of it.

check-ci-images.sh, mirror-ci-images.sh, check-bun-version.sh and check-playwright-version.sh,
and the `row` and `record` steps of .github/workflows/ci-image-build.yaml, run or import it from
the repository they work on, from that repository's root (the importers with
`PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts${PYTHONPATH:+:$PYTHONPATH} python3`, the
workflow's steps with `PYTHONPATH=.github/scripts`). The `row` step runs it with the
Dockerfile the call builds: it reads which row is built from that Dockerfile and hashes the whole
build recipe with recipe_sha256, the hash the gate's rule 10 reads back out of the published
image's label; the `record` step takes that image's tag from row_tag. One
module, because the gate and the copy must read a row the same way: a row the gate counts as the
library/golang row and the copy did not would escape the copy's Go check, and a row one reader
counts as built and another as copied would be `crane copy`'d from a Dockerfile or held to an
upstream tag it has not got. The build and the gate read BUILT_IMAGES here for the same reason,
and `mirror-ci-images.sh pin-built` verifies a digest with attestation_verify_args, so every
verifier of a built row holds it to one signer policy.
"""

import hashlib
import json
import os
import re
import subprocess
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


def canonical_host(host: str) -> str:
    """`host` with an explicit :443 taken off. A job's `services:` and `container:` images name
    the package as ghcr.io:443/…, so that the runner pulls them with no login (rule 4 of
    .github/scripts/check-ci-images.sh), and that port names the registry the bare host names:
    https is 443, so the two spellings are one registry and one package. Every reader of a
    reference compares hosts through this, and tools/bazelci/runtimeinputs holds the same rule in
    Go, so an image's identity and a check's verdict do not turn on which spelling a file uses.
    Another port is another registry, and keeps its port."""
    bare, found, port = host.rpartition(":")
    return bare if found and port == "443" else host


def same_repository(reference: str, repository: str) -> bool:
    """Whether `reference` names `repository` (a host and path, as `ghcr.io/owner/name`), under
    either spelling of its host. A reference this cannot read names no repository."""
    parts = split_reference(reference)
    if parts is None:
        return False
    host, path, _, _ = parts
    return f"{canonical_host(host)}/{path}" == repository


def canonical_reference(reference: str) -> str:
    """`reference` with canonical_host applied to its registry host, so either spelling of the
    package reads as `ghcr.io/…`. A first path element with a port is always a host, since a
    repository's path components hold no colon; a reference without one is left as it is. The
    shell readers call this (`python3 -c`), so no second copy of the rule is written in bash, and
    with PYTHONDONTWRITEBYTECODE=1, so the call leaves no .pyc in the tree it reads. Usage from a
    shell: PYTHONDONTWRITEBYTECODE=1 python3 -c 'import sys; sys.path.insert(0, sys.argv[1]);
    from ci_images import canonical_reference; print(canonical_reference(sys.argv[2]))'
    <this directory> <ref>"""
    host, slash, rest = reference.partition("/")
    return f"{canonical_host(host)}/{rest}" if slash and ":" in host else reference


def from_image(instruction: str) -> str:
    """The image a Dockerfile `FROM` instruction names: its first word after `FROM` that is not
    a flag (`--platform=…`), or "" where it names none. `FROM [--platform=<p>] <image> [AS <n>]`
    puts its flags first, so the word after `FROM` is not always the image."""
    words = instruction.split()
    rest = [word for word in words[1:] if not word.startswith("--")]
    return rest[0] if rest else ""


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
# .github/workflows/ci-image-build.yaml builds and pushes. A row carries exactly one of them.
UPSTREAM = "upstream"
BUILT = "built"


class BuiltImage(NamedTuple):
    """A Dockerfile's row: the image label its build writes the recipe hash into, the
    platforms the image is built for, each on a runner of its own architecture, the workflow
    whose attestation of a digest vouches that this repository built it, the source ref
    that attestation must name, or None for any ref of the repository, an optional build
    context wider than the Dockerfile's directory, narrowed by its Dockerfile-specific ignore
    file, and the rows of TOOLS_MANIFEST that the build's `ci_tools_*` calls read."""

    label: str
    platforms: tuple[str, ...]
    signer: str
    source_ref: str | None
    context: str | None = None
    tool_rows: tuple[str, ...] = ()


# Each registered Dockerfile, its recipe label, the platforms the row must run on, its signer and
# the ref its attestation must name. .github/workflows/image-publish.yaml calls BUILT_WORKFLOW
# for each of them on a push to main, and for each row that accepts any ref on a dispatch of any
# branch or tag too, and that workflow's attest job signs every digest it pushes, so the reusable
# workflow is the signer GitHub names in the attestation's certificate. A row that accepts any ref
# takes the digest a pull request that changes its recipe dispatched on its own branch. The
# tar-build row builds the tar of the worker image that production runs, so it takes only a
# digest that main published, and build_outputs refuses to build its image on any other ref.
BUILT_WORKFLOW = ".github/workflows/ci-image-build.yaml"
# The tool manifest a build reads through .github/scripts/ci-tools.sh. A recipe holds the rows its
# BuiltImage names rather than the whole file: a pin of another tool changes nothing the build reads.
TOOLS_MANIFEST = ".github/ci-tools.yaml"
BUILT_IMAGES = {
    ".github/docker/browser.Dockerfile": BuiltImage(
        "legion.browser-image.source-sha256", ("linux/amd64",), BUILT_WORKFLOW, None
    ),
    ".github/pgvector-textsearch/pgvector-textsearch.Dockerfile": BuiltImage(
        "legion.pgvector-textsearch-image.source-sha256",
        ("linux/amd64", "linux/arm64"),
        BUILT_WORKFLOW,
        None,
    ),
    ".github/runner-image/runner.Dockerfile": BuiltImage(
        "legion.runner-image.source-sha256",
        ("linux/amd64", "linux/arm64"),
        BUILT_WORKFLOW,
        None,
        context=".github",
        tool_rows=("bazel", "bazel-aarch64", "bazelisk", "bazelisk-aarch64"),
    ),
    ".github/tar-build/tar-build.Dockerfile": BuiltImage(
        "legion.tar-build-image.source-sha256",
        ("linux/amd64",),
        BUILT_WORKFLOW,
        "refs/heads/main",
    ),
}

# The repository whose workflows sign every built row.
REPOSITORY = "cybermonklabs/legion"


def built_image(source: str) -> BuiltImage | None:
    return BUILT_IMAGES.get(Path(source).as_posix())


def publisher_identity(dockerfile: str, repository: str) -> str:
    """The certificate identity an attestation of a digest of `dockerfile`'s image must carry,
    as the regular expression `gh attestation verify --cert-identity-regex` takes: the
    registered signer workflow of `repository`, at the row's source ref or at any ref of it.
    It names the workflow's whole path, because gh's --signer-workflow matches that path as a
    prefix, which would accept a workflow whose name only starts the same."""
    image = built_image(dockerfile)
    if image is None:
        raise ValueError(f"{dockerfile} is not a Dockerfile registered in BUILT_IMAGES")
    ref = "refs/" if image.source_ref is None else re.escape(image.source_ref) + "$"
    return f"^{re.escape(f'https://github.com/{repository}/{image.signer}')}@{ref}"


def attestation_verify_args(
    dockerfile: str, registry: str, digest: str, repository: str
) -> tuple[str, ...]:
    """The `gh` arguments that verify `registry@digest` was pushed and attested by
    `dockerfile`'s signer in `repository`, on a GitHub-hosted runner, at the row's source ref
    when it names one. The signer is a reusable workflow, which gh's --repo does not
    identify, so --repo alone would accept an attestation any workflow of it made."""
    if not DIGEST.fullmatch(digest):
        raise ValueError(f"{digest} is not a sha256 manifest digest")
    args = (
        "attestation", "verify", f"oci://{registry}@{digest}",
        "--repo", repository,
        "--cert-identity-regex", publisher_identity(dockerfile, repository),
        "--deny-self-hosted-runners",
    )
    source_ref = built_image(dockerfile).source_ref
    if source_ref is not None:
        args += ("--source-ref", source_ref)
    return args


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

    The rule is here and not in its gate because the build writes the tag and the gate holds the
    row to it: .github/workflows/ci-image-build.yaml tags what it pushed with what this returns,
    and check-ci-images.sh refuses a row whose tag is not what this returns, so a second copy of
    the rule would be a tag the build writes and the gate refuses. The eight characters are what
    keep one tag on one digest."""
    short = digest.partition(":")[2][:8]
    if kind == BUILT:
        # A repository path, so PurePosixPath and not Path: the separator is the one the row is
        # written with, whatever the reader's platform.
        return f"{PurePosixPath(source).stem}-{short}"
    _, path, carried, _ = upstream_parts(source)
    parts = [part for part in (path.rpartition("/")[2], carried, short) if part]
    return "-".join(parts)


def recipe_tag(dockerfile: str, recipe: str) -> str:
    """The second tag an image of a row that names a source ref carries once that ref built it:
    the stem of the Dockerfile's name, the word recipe, then the first twelve hex characters of
    the recipe's sha256 (recipe_sha256). image-publish.yaml's tar-build-recipe-tag job writes it,
    and build_outputs reads it on a push to that ref, so a row that still pins an older recipe's
    image reuses the image that ref already built rather than building it on every push. It is a
    pointer and not a proof: any writer of the package can move a tag, so the build still holds
    the image's label to the recipe, and pin-built still verifies its attestation."""
    return f"{PurePosixPath(dockerfile).stem}-recipe-{recipe[:12]}"


# ---------------------------------------------------------------- a built row's build recipe
def recipe_files(dockerfile: str) -> tuple[Path, ...]:
    source = Path(dockerfile)
    if not source.is_file():
        raise FileNotFoundError(
            f"{dockerfile} is not a file of this tree, so there is no build recipe to hash"
        )
    image = built_image(dockerfile)
    manifest = Path(TOOLS_MANIFEST) if image is not None and image.tool_rows else None
    if image is None or image.context is None:
        return tuple(sorted(
            (path for path in source.parent.rglob("*") if path.is_file() and path != manifest),
            key=lambda path: path.as_posix(),
        ))

    # Bazel targets that read only the reference grammar ship this file without workflow_paths.py.
    from workflow_paths import dockerignore_filter

    context = Path(image.context)
    ignore = Path(f"{dockerfile}.dockerignore")
    ignored = dockerignore_filter(ignore.as_posix())
    files = {source, ignore}
    files.update(
        path for path in context.rglob("*")
        if path.is_file()
        and path != manifest
        and not ignored(path.relative_to(context).as_posix())
    )
    return tuple(sorted(files, key=lambda path: path.as_posix()))


def recipe_tool_rows(dockerfile: str) -> list[tuple[str, dict]]:
    """Each TOOLS_MANIFEST row the Dockerfile's BuiltImage names, by name. A named row the
    manifest lacks, or holds twice, raises: its fields are part of the recipe."""
    image = built_image(dockerfile)
    if image is None or not image.tool_rows:
        return []
    import yaml

    rows: dict[str, list[dict]] = {}
    for row in yaml.safe_load(Path(TOOLS_MANIFEST).read_text())["tools"]:
        rows.setdefault(row["name"], []).append(row)
    found = []
    for name in sorted(image.tool_rows):
        if len(rows.get(name, [])) != 1:
            raise ValueError(
                f"{TOOLS_MANIFEST} holds {len(rows.get(name, []))} rows named {name}, which "
                f"BuiltImage lists for {dockerfile}; its recipe needs exactly one"
            )
        found.append((name, rows[name][0]))
    return found


RUN_FLAGS = re.compile(r"^(?:--[A-Za-z][\w-]*(?:=\S*)?\s+)*")
RUN_HEREDOC = re.compile(r"<<(-?)(?:'(\w+)'|\"(\w+)\"|(\w+))")
HEREDOC = re.compile(r"(?<!<)<<(?!<)-?[\"']?[A-Za-z_]")
ROW_NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9._+-]*")


def tool_row_calls(dockerfile: str) -> list[tuple[int, str, str | None, str]]:
    """The RUN line, function suffix, literal row name (or None), and JSON first argument of
    each `ci_tools_*` command. shell_commands.py finds command position. An unsupported heredoc
    or a word joined across a Dockerfile continuation raises DockerfileUnreadable."""
    from shell_commands import command_of, commands_of
    from workflow_paths import (
        DockerfileUnreadable,
        docker_lines,
        dockerfile_instructions,
        read_docker_file,
    )

    text = read_docker_file(dockerfile)
    lines = docker_lines(text)
    calls = []
    heredoc_end = 0
    for line, instruction, arguments in dockerfile_instructions(text):
        # The instruction reader has no heredoc state, so its body must not count as instructions.
        if line <= heredoc_end or instruction != "RUN":
            continue
        # The shared instruction reader inserts a space at each continuation. It cannot preserve a
        # joined shell word, so refuse that spelling instead of accepting only its literal prefix.
        for raw in lines[line - 1 :]:
            stripped = raw.rstrip()
            if not stripped or stripped.lstrip().startswith("#"):
                continue
            if not stripped.endswith("\\"):
                break
            if len(stripped) > 1 and not stripped[-2].isspace():
                raise DockerfileUnreadable(
                    f"line {line}: word split across a Dockerfile continuation. "
                    f"Keep each shell word on one line and put a space before its continuation"
                )
        body = RUN_FLAGS.sub("", arguments, count=1)
        heredoc = RUN_HEREDOC.fullmatch(body)
        if heredoc:
            delimiter = next(word for word in heredoc.groups()[1:] if word is not None)
            first = next(
                (
                    index
                    for index in range(line - 1, len(lines))
                    if lines[index].rstrip().endswith(heredoc.group(0))
                ),
                len(lines),
            )
            end = first + 1
            while end < len(lines) and (
                lines[end].lstrip("\t") if heredoc.group(1) else lines[end]
            ) != delimiter:
                end += 1
            if end >= len(lines):
                raise DockerfileUnreadable(
                    f"line {line}: this RUN heredoc has no line {delimiter} that ends it"
                )
            body = "\n".join(lines[first + 1 : end])
            heredoc_end = end + 1
        if HEREDOC.search(body):
            raise DockerfileUnreadable(
                f"line {line}: unsupported RUN heredoc form; write the commands after one "
                f"`<<WORD` that follows the RUN's flags"
            )
        words = None
        if body.startswith("["):
            try:
                words = json.loads(body)
            except json.JSONDecodeError:
                pass
        if isinstance(words, list) and all(isinstance(word, str) for word in words):
            commands = command_of(words)
        else:
            commands = commands_of(body)
        for command in commands:
            if not command[0].startswith("ci_tools_"):
                continue
            argument = command[1] if len(command) > 1 else None
            name = argument if argument is not None and ROW_NAME.fullmatch(argument) else None
            calls.append((
                line,
                command[0].removeprefix("ci_tools_"),
                name,
                "" if argument is None else json.dumps(argument),
            ))
    return calls


def recipe_sha256(dockerfile: str, workflow: str) -> str:
    """The sha256 of the whole recipe a `built:` row's image is built from: the Dockerfile's own
    path, its effective context files, every field of the TOOLS_MANIFEST rows its BuiltImage
    names, the workflow file that runs the build, and the registered platform list if any. The
    context defaults to every file under the Dockerfile's directory. A registered wider context
    hashes only the files its Dockerfile-specific ignore file keeps, plus the Dockerfile, ignore
    file and context path. In either context, named rows replace the whole TOOLS_MANIFEST in the
    hash, though BuildKit receives that whole file. The runner's .github context keeps
    .github/ci-images.yaml out of its recipe: pin-built rewrites the runner's row there, so
    hashing it would move the recipe that the pin records.
    Paths are relative to the repository root, which is where every reader runs.

    Each file is folded in as its path and the sha256 of its bytes, in the order those paths
    sort, so a byte changed in any of them moves the hash, and so do a file added to the
    context and a file renamed inside it — both of which change what the build receives while
    every file it reads today stays as it was.

    The Dockerfile's path is folded in ahead of them because the context is the directory and
    not the file: two rows naming two Dockerfiles of one directory read the same files, so
    without that path they would hash alike, and a row built from the other file of
    .github/docker would carry the hash the browser image's own label holds — rule 10 of
    .github/scripts/check-ci-images.sh would pass it on that label, and rule 8, which refuses
    such a row in the tree mode (//.github/scripts:check_ci_images_tree) because rule 10 refuses
    it over the network, would be resting on a refusal that never came. The build is told which
    file to build (the build step's `file:`), so that name is as much of the recipe as the bytes
    it names.

    Each of these decides the bytes that get pushed. The Dockerfile and
    every other file of the context, because the build reads them: a `COPY` takes a context
    file into the image, and a context file no `COPY` names today is one the next edit of the
    Dockerfile can name. The named rows, because the build fetches their assets by their
    digests and sources; rule 14 of .github/scripts/check-ci-images.sh holds the list to the
    rows the Dockerfile's `ci_tools_*` calls name, so no fetched row is left out. The workflow,
    because the build is more than its Dockerfile: its `labels:`, `outputs:`, `platforms:`,
    `provenance:` and build-args, the pin of the action that runs the build and the pin of the
    BuildKit image it runs in each decide what the push leaves in the package while no file of
    the context has moved.

    One function, and three readers of it: .github/workflows/ci-image-build.yaml hashes the
    recipe to decide whether this head's image is the published one, stamps the hash it got
    into the image it pushes under the label registered for that Dockerfile, and rule 10 of
    .github/scripts/check-ci-images.sh reads that label back out of the published image and
    holds it equal to this same hash. Two copies of the rule would differ on the first change
    neither reader covered alike: the build would push an image its own gate then refuses, or
    the gate would pass a row whose image was built from something else.

    A tree holding no such Dockerfile raises rather than hashing what is there: the walk of a
    directory that is not there yields nothing, and the hash of nothing is a perfectly good
    hash of the wrong recipe."""
    source = Path(dockerfile)
    context = recipe_files(dockerfile)
    folded = hashlib.sha256()
    # Which file of the context the build builds, before the files themselves, closed by a NUL
    # like each of them: no path can hold one, so no pair of recipes folds to the same bytes.
    folded.update(source.as_posix().encode())
    folded.update(b"\0")
    image = built_image(dockerfile)
    if image is not None:
        # A table-only change to the platform list must not reuse the old published digest.
        folded.update(json.dumps(image.platforms).encode())
        folded.update(b"\0")
        if image.context is not None:
            folded.update(image.context.encode())
            folded.update(b"\0")
    for path in (*context, Path(workflow)):
        # The path and the bytes both, each closed by a NUL: a hash folding bytes alone would
        # not move when two context files swapped names, and the file's own digest is what
        # keeps one file's bytes from running into the next one's.
        folded.update(path.as_posix().encode())
        folded.update(b"\0")
        folded.update(hashlib.sha256(path.read_bytes()).hexdigest().encode())
        folded.update(b"\0")
    for name, row in recipe_tool_rows(dockerfile):
        folded.update(f"{TOOLS_MANIFEST}#{name}".encode())
        folded.update(b"\0")
        folded.update(json.dumps(row, sort_keys=True).encode())
        folded.update(b"\0")
    return folded.hexdigest()


def tagged_digest(registry: str, tag: str) -> str:
    """The digest `registry:tag` names, or empty where the package holds no such tag or crane
    cannot read it: either way the build reads the row's own digest instead, which is the safe
    side, since a read it cannot make costs a build and never a reuse."""
    try:
        done = subprocess.run(
            ("crane", "digest", f"{registry}:{tag}"),
            capture_output=True, text=True, timeout=30, check=False,
        )
    except (OSError, subprocess.TimeoutExpired) as error:
        print(f"::notice::crane could not read {registry}:{tag}: {error}", file=sys.stderr)
        return ""
    found = done.stdout.strip()
    return found if done.returncode == 0 and DIGEST.fullmatch(found) else ""


def build_outputs(dockerfile: str, context: str) -> None:
    """Write the build's row and recipe metadata as GitHub Actions step outputs. `digest` is the
    published digest the build reuses when its label carries this recipe; empty, it publishes.

    A row whose BuiltImage names a source ref is built on that ref alone, and this refuses any
    other before the build, so neither a dispatch of image-publish.yaml nor one of
    BUILT_WORKFLOW pushes or attests its image there. The refusal is here, which the build's
    prepare job runs, because BUILT_WORKFLOW is part of every row's recipe: an edit of it would
    move every row. On that ref a push reuses the image recipe_tag names for this recipe where
    the package holds one, since the row keeps an older recipe's digest until a change of its
    own moves it; and a dispatch publishes the image even when its label carries this recipe,
    since a push publishes only a changed recipe: it is how such a row whose pin another ref
    built gets a digest its own ref built and attested."""
    import yaml

    image = BUILT_IMAGES.get(dockerfile)
    if image is None:
        raise SystemExit(f"::error::{dockerfile} is not a Dockerfile registered in BUILT_IMAGES")
    expected_context = image.context or Path(dockerfile).parent.as_posix()
    if context != expected_context:
        raise SystemExit(
            f"::error::{context} must be {expected_context}, "
            f"the registered build context for {dockerfile}"
        )
    ref = os.environ.get("GITHUB_REF", "")
    if image.source_ref is not None and ref != image.source_ref:
        raise SystemExit(
            f"::error::{dockerfile}'s image is built and attested on {image.source_ref} alone, "
            f"and this run is on {ref or 'no ref'}, so it builds, pushes and attests nothing. "
            f"Merge the recipe change, and the push to {image.source_ref} publishes the image."
        )
    images = Path(".github/ci-images.yaml")
    document = yaml.safe_load(images.read_text())
    rows = [
        row for row in document["images"]
        if (kind := row_kind(row)) and kind[0] == BUILT and Path(kind[1]) == Path(dockerfile)
    ]
    if len(rows) > 1:
        raise SystemExit(f"::error file={images}::{len(rows)} rows are built from {dockerfile}. Leave one row.")
    recipe = recipe_sha256(dockerfile, BUILT_WORKFLOW)
    # The first push publishes without a row. A later push records the digest it printed.
    digest = rows[0]["digest"] if rows else ""
    if image.source_ref is not None:
        if os.environ.get("GITHUB_EVENT_NAME") == "workflow_dispatch":
            print(f"::notice::a dispatch on {ref} publishes {dockerfile}'s image whatever label the row's image carries", file=sys.stderr)
            digest = ""
        else:
            digest = tagged_digest(document["registry"], recipe_tag(dockerfile, recipe)) or digest
    print(f"registry={document['registry']}")
    print(f"digest={digest}")
    print(f"label={image.label}")
    print(f"platforms={json.dumps(image.platforms)}")
    print(f"image-key={Path(dockerfile).stem}")
    print(f"source={recipe}")


def recipe_tag_output(dockerfile: str, digest: str) -> None:
    """Print the recipe tag image-publish.yaml's tar-build-recipe-tag job puts on `digest`, the
    digest its build reported, or nothing where that is the row's own digest: a build that
    reused the row's image built nothing, and that image may be one another ref built."""
    import yaml

    document = yaml.safe_load(Path(".github/ci-images.yaml").read_text())
    pinned = {
        row["digest"] for row in document["images"]
        if (kind := row_kind(row)) and kind[0] == BUILT and Path(kind[1]) == Path(dockerfile)
    }
    if digest not in pinned:
        print(recipe_tag(dockerfile, recipe_sha256(dockerfile, BUILT_WORKFLOW)))


if __name__ == "__main__":
    if len(sys.argv) == 4 and sys.argv[1] == "recipe-tag":
        recipe_tag_output(*sys.argv[2:])
    elif len(sys.argv) == 3:
        build_outputs(*sys.argv[1:])
    else:
        raise SystemExit("usage: ci_images.py <dockerfile> <context> | ci_images.py recipe-tag <dockerfile> <digest>")
