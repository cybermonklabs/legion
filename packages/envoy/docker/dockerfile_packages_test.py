"""The merge window and intake receiver Dockerfiles copy Envoy's Go packages one by one into their
build stage, and each must copy exactly the packages its program is built from. Only the release
builds these Dockerfiles, while CI builds the programs with Bazel, so a package a program starts to
import broke only the release (legion#13801's commitid).
"""

import re
from pathlib import Path
import unittest


DOCKER = Path(__file__).resolve().parent
# Each Dockerfile, its program and the genquery of the program's go_library rules and their srcs and
# embedsrcs, one "<kind> <label>" a line (../BUILD.bazel).
IMAGES = {
    "merge-window.Dockerfile": ("cmd/merge-window", "merge_window_dockerfile_packages"),
    "intake-receiver.Dockerfile": ("cmd/intake-receiver", "intake_receiver_dockerfile_packages"),
}
MODULE = "COPY packages/envoy/go.mod packages/envoy/go.sum ./"
PACKAGE = re.compile(r"COPY packages/envoy/(\S+)/\*\.go \./\1/")


def instructions(dockerfile):
    """The Dockerfile's instructions, each continued line joined to the one before it."""
    return re.sub(r"\\\n", " ", dockerfile).splitlines()


def faults(dockerfile, query):
    built, other = set(), []
    for line in query.splitlines():
        kind, _, label = line.rpartition(" ")
        if not label.startswith("//"):
            continue  # A Go module of another repository, which go downloads.
        if kind == "go_library rule":
            # A label outside packages/envoy keeps its //, so no COPY line matches it.
            built.add(label.partition(":")[0].removeprefix("//packages/envoy/"))
        elif not (kind == "source file" and label.endswith(".go")):
            other.append(f"{label}: the program is built from this {kind}, which no *.go COPY line copies")
    copied, stage, compiled = set(), None, False
    for line in instructions(dockerfile):
        words = line.split()
        if words[:1] and words[0].upper() == "FROM":
            stage = words[-1] if len(words) > 2 and words[-2].upper() == "AS" else None
        compiled = compiled or (stage == "build" and "go build" in line)
        if not (words[:1] and words[0].upper() == "COPY" and "packages/envoy/" in line) or line == MODULE:
            continue
        match = PACKAGE.fullmatch(line)
        if match and stage == "build" and not compiled:
            copied.add(match.group(1))
        else:
            other.append(f"{line}: not COPY packages/envoy/<dir>/*.go ./<dir>/ in the build stage before go build")
    return (
        [f"{directory}: the program is built from it, and no COPY line copies it" for directory in sorted(built - copied)]
        + [f"{directory}: a COPY line copies it, and the program is not built from it" for directory in sorted(copied - built)]
        + other
    )


def read(name):
    program, query = IMAGES[name]
    return program, (DOCKER / name).read_text(), (DOCKER.parent / query).read_text()


class DockerfilePackagesTest(unittest.TestCase):
    maxDiff = None

    def test_each_dockerfile_copies_the_packages_its_program_is_built_from(self):
        for name in IMAGES:
            with self.subTest(dockerfile=name):
                program, dockerfile, query = read(name)
                # A query of another program, or an empty one, does not name this program.
                self.assertIn(f"go_library rule //packages/envoy/{program}:", query)
                self.assertEqual(faults(dockerfile, query), [])

    def test_every_dockerfile_that_copies_packages_one_by_one_is_checked(self):
        dockerfiles = sorted(path.name for path in DOCKER.glob("*Dockerfile"))
        self.assertIn("Dockerfile", dockerfiles)
        unchecked = [name for name in dockerfiles if name not in IMAGES and any(map(PACKAGE.fullmatch, instructions((DOCKER / name).read_text())))]
        self.assertEqual(unchecked, [])

    def test_a_dockerfile_without_one_of_its_copy_lines_fails(self):
        for name in IMAGES:
            program, dockerfile, query = read(name)
            lines = dockerfile.splitlines()
            copies = [line for line in lines if PACKAGE.fullmatch(line)]
            self.assertGreater(len(copies), 1)
            for line in copies:
                with self.subTest(dockerfile=name, removed=line):
                    kept = "\n".join(other for other in lines if other != line)
                    missing = PACKAGE.fullmatch(line).group(1)
                    self.assertEqual(faults(kept, query), [f"{missing}: the program is built from it, and no COPY line copies it"])

    def test_a_dockerfile_with_an_extra_copy_line_fails(self):
        for name in IMAGES:
            with self.subTest(dockerfile=name):
                program, dockerfile, query = read(name)
                extra = dockerfile.replace(MODULE, MODULE + "\nCOPY packages/envoy/internal/unused/*.go ./internal/unused/")
                self.assertEqual(faults(extra, query), ["internal/unused: a COPY line copies it, and the program is not built from it"])

    def test_a_copy_outside_the_build_stage_or_of_another_form_fails(self):
        program, dockerfile, query = read("merge-window.Dockerfile")
        line = f"COPY packages/envoy/{program}/*.go ./{program}/"
        missing = f"{program}: the program is built from it, and no COPY line copies it"
        not_copied = ": not COPY packages/envoy/<dir>/*.go ./<dir>/ in the build stage before go build"
        for moved, copy in (
            (dockerfile.replace(line + "\n", "") + line + "\n", line),
            (dockerfile.replace(line, f"COPY packages/envoy/{program} ./{program}"), f"COPY packages/envoy/{program} ./{program}"),
            (dockerfile.replace(line, f"COPY --chown=0:0 packages/envoy/{program}/*.go ./{program}/"), f"COPY --chown=0:0 packages/envoy/{program}/*.go ./{program}/"),
            (dockerfile.replace(line, f"COPY \\\n    packages/envoy/{program}/*.go ./{program}/"), f"COPY      packages/envoy/{program}/*.go ./{program}/"),
        ):
            with self.subTest(copy=copy):
                self.assertEqual(faults(moved, query), [missing, copy + not_copied])

    def test_a_package_outside_envoy_or_an_input_other_than_go_source_fails(self):
        program, dockerfile, query = read("merge-window.Dockerfile")
        extra = (
            "\ngo_library rule //packages/clock:clock\nsource file //packages/envoy/commitid:worker.txt\n"
            "generated file //packages/envoy/commitid:made.go\nsource file @@gazelle++go_deps+org_golang_x_sys//unix:asm_linux_amd64.s\n"
        )
        self.assertEqual(faults(dockerfile, query + extra), [
            "//packages/clock: the program is built from it, and no COPY line copies it",
            "//packages/envoy/commitid:worker.txt: the program is built from this source file, which no *.go COPY line copies",
            "//packages/envoy/commitid:made.go: the program is built from this generated file, which no *.go COPY line copies",
        ])
