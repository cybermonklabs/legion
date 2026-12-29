"""The merge window and intake receiver Dockerfiles copy Envoy's Go packages one by one into their
build stage, and each must copy exactly the packages its program is built from. Only the release
builds these Dockerfiles, while CI builds the programs with Bazel, so a package a program starts to
import broke only the release (legion#13801's commitid).

Each package is copied by one `COPY packages/envoy/<dir>/*.go ./<dir>/` line, and those lines run
together straight after the build stage's copy of go.mod and go.sum. A copy anywhere else (after a
RUN, outside the build stage, or of another form) is a fault, so no copy can reach the stage after
the program compiles. A Dockerfile in this directory with a `packages/envoy/<dir>/*.go` source must
be listed in IMAGES.
"""

import re
from pathlib import Path
import unittest


DOCKER = Path(__file__).resolve().parent
# Each Dockerfile, its program, and the genquery of the program's go_library rules and the sources
# they are built from, one "<kind> <label>" a line (../BUILD.bazel).
IMAGES = {
    "merge-window.Dockerfile": ("cmd/merge-window", "merge_window_dockerfile_packages"),
    "intake-receiver.Dockerfile": ("cmd/intake-receiver", "intake_receiver_dockerfile_packages"),
}
BUILD_STAGE = "build"
MODULE = "COPY packages/envoy/go.mod packages/envoy/go.sum ./"
PACKAGE = re.compile(r"COPY packages/envoy/(\S+)/\*\.go \./\1/")
GO_FILES = re.compile(r"packages/envoy/\S+/\*\.go")
# A Go file of the package itself. A nested file no *.go copies, and a _test.go file the root
# .dockerignore keeps out of the build context, would each need a copy of their own.
GO_FILE = re.compile(r"[^/]+(?<!_test)\.go")
# The filegroup of a go_library's mutation control branch (bazel/go/library.bzl's _control_selects),
# which only a go_control_run_test builds, and the name of that library.
CONTROL = re.compile(r"(.+)_control_sources_(?:srcs|embedsrcs)")
PLACE = f"not in the run of COPY packages/envoy/<dir>/*.go ./<dir>/ lines straight after {MODULE} in the {BUILD_STAGE} stage"


def instructions(dockerfile):
    """The Dockerfile's instructions, one a line: each continuation joined, each run of blanks one
    space as Docker reads it, and blank and comment lines left out."""
    lines = (" ".join(line.split()) for line in re.sub(r"\\\n", " ", dockerfile).splitlines())
    return [line for line in lines if line and not line.startswith("#")]


def is_copy(line):
    return line.split()[0].upper() in ("COPY", "ADD")


def faults(dockerfile, query):
    rows = [line.rpartition(" ")[::2] for line in query.splitlines()]
    libraries = {label for kind, label in rows if kind == "go_library rule"}
    built, other = set(), []
    for kind, label in rows:
        if not label.startswith("//"):
            continue  # A Go module of another repository, which go downloads.
        package, _, name = label.partition(":")
        control = CONTROL.fullmatch(name)
        if kind == "go_library rule":
            # A label outside packages/envoy keeps its //, so no COPY line matches it.
            built.add(package.removeprefix("//packages/envoy/"))
        elif kind == "filegroup rule" and control and f"{package}:{control.group(1)}" in libraries:
            continue
        elif kind != "source file" or not GO_FILE.fullmatch(name):
            other.append(f"{label}: the program is built from this {kind}, which no *.go COPY line copies")
    copied, stage, run, modules = set(), None, False, 0
    for line in instructions(dockerfile):
        words = line.split()
        if words[0].upper() == "FROM":
            stage = words[-1].lower() if len(words) > 2 and words[-2].upper() == "AS" else None
        if stage == BUILD_STAGE and line == MODULE:
            modules += 1
            run = modules == 1
            continue
        match = PACKAGE.fullmatch(line)
        if run and match:
            copied.add(match.group(1))
            continue
        run = False
        if line == MODULE or is_copy(line) and any(word.startswith("packages/envoy/") for word in words):
            other.append(f"{line}: {PLACE}")
    if modules != 1:
        other.append(f"the {BUILD_STAGE} stage holds {modules} lines {MODULE}, not one")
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

    def test_every_dockerfile_that_copies_go_files_of_envoy_is_checked(self):
        dockerfiles = sorted(path.name for path in DOCKER.glob("*Dockerfile"))
        self.assertIn("Dockerfile", dockerfiles)
        unchecked = [
            name for name in dockerfiles if name not in IMAGES
            and any(is_copy(line) and GO_FILES.search(line) for line in instructions((DOCKER / name).read_text()))
        ]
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

    def test_a_copy_in_another_place_or_form_fails(self):
        program, dockerfile, query = read("merge-window.Dockerfile")
        line = f"COPY packages/envoy/{program}/*.go ./{program}/"
        without = dockerfile.replace(line + "\n", "")
        runtime = without.rindex("\nFROM ")
        for moved, copy in (
            (without + line + "\n", line),  # in the runtime stage
            (without[:runtime] + "\n" + line + without[runtime:], line),  # in the build stage, after it compiles
            (without.replace("RUN mkdir", line + "\nRUN mkdir").replace(MODULE, MODULE + "\nRUN true"), line),  # after a RUN
            (dockerfile.replace(line, f"COPY packages/envoy/{program} ./{program}"), f"COPY packages/envoy/{program} ./{program}"),
            (dockerfile.replace(line, f"COPY --chown=0:0 packages/envoy/{program}/*.go ./{program}/"), f"COPY --chown=0:0 packages/envoy/{program}/*.go ./{program}/"),
            (dockerfile.replace(line, line.replace("COPY", "ADD")), line.replace("COPY", "ADD")),
        ):
            with self.subTest(copy=copy, moved=moved):
                got = faults(moved, query)
                self.assertIn(f"{program}: the program is built from it, and no COPY line copies it", got)
                self.assertIn(
                    f"{copy}: not in the run of COPY packages/envoy/<dir>/*.go ./<dir>/ lines straight after"
                    " COPY packages/envoy/go.mod packages/envoy/go.sum ./ in the build stage",
                    got,
                )

    def test_a_copy_written_with_other_spacing_is_the_same_copy(self):
        program, dockerfile, query = read("merge-window.Dockerfile")
        line = f"COPY packages/envoy/{program}/*.go ./{program}/"
        for spaced in (line.replace("COPY ", "COPY  "), line.replace("COPY ", "COPY \\\n    "), line + "\n# a comment\n"):
            with self.subTest(copy=spaced):
                self.assertEqual(faults(dockerfile.replace(line, spaced), query), [])

    def test_a_dockerfile_without_one_module_copy_in_its_build_stage_fails(self):
        program, dockerfile, query = read("merge-window.Dockerfile")
        module = "COPY packages/envoy/go.mod packages/envoy/go.sum ./"
        for changed, count in ((dockerfile.replace(" AS build\n", "\n"), "0"), (dockerfile.replace(module, module + "\n" + module), "2")):
            with self.subTest(count=count):
                self.assertEqual(faults(changed, query)[-1], f"the build stage holds {count} lines {module}, not one")
        # Docker reads a stage name in any case.
        self.assertEqual(faults(dockerfile.replace(" AS build\n", " as BUILD\n"), query), [])

    def test_a_package_outside_envoy_or_an_input_other_than_go_source_fails(self):
        program, dockerfile, query = read("merge-window.Dockerfile")
        extra = (
            "\ngo_library rule //packages/clock:clock\nsource file //packages/envoy/commitid:worker.txt\n"
            "source file //packages/envoy/commitid:assets/worker.go\nsource file //packages/envoy/commitid:fixture_test.go\n"
            "generated file //packages/envoy/commitid:made.go\nsource file @@gazelle++go_deps+org_golang_x_sys//unix:asm_linux_amd64.s\n"
        )
        self.assertEqual(faults(dockerfile, query + extra), [
            "//packages/clock: the program is built from it, and no COPY line copies it",
            "//packages/envoy/commitid:worker.txt: the program is built from this source file, which no *.go COPY line copies",
            "//packages/envoy/commitid:assets/worker.go: the program is built from this source file, which no *.go COPY line copies",
            "//packages/envoy/commitid:fixture_test.go: the program is built from this source file, which no *.go COPY line copies",
            "//packages/envoy/commitid:made.go: the program is built from this generated file, which no *.go COPY line copies",
        ])

    def test_only_the_control_sources_of_a_library_the_program_is_built_from_are_left_out(self):
        program, dockerfile, query = read("merge-window.Dockerfile")
        library = "//packages/envoy/commitid:commitid"
        self.assertIn(f"go_library rule {library}\n", query)
        control = f"filegroup rule {library}_control_sources_srcs\nfilegroup rule {library}_control_sources_embedsrcs\n"
        self.assertEqual(faults(dockerfile, query + control), [])
        strangers = (
            f"filegroup rule {library}_original_srcs\n"
            "filegroup rule //packages/envoy/nowhere:nowhere_control_sources_srcs\n"
        )
        self.assertEqual(faults(dockerfile, query + strangers), [
            f"{library}_original_srcs: the program is built from this filegroup rule, which no *.go COPY line copies",
            "//packages/envoy/nowhere:nowhere_control_sources_srcs: the program is built from this filegroup rule, which no *.go COPY line copies",
        ])
