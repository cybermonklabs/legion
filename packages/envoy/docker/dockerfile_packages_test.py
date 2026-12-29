"""Each Dockerfile that copies Envoy's Go packages one by one copies exactly the packages its
program is built from. Only the release builds these Dockerfiles, while CI builds the programs with
Bazel, so a package a program starts to import broke only the release (legion#13801's commitid).
"""

import re
from pathlib import Path
import unittest


DOCKER = Path(__file__).resolve().parent
# Each Dockerfile, its program and the genquery of the program's go_library deps (../BUILD.bazel).
IMAGES = {
    "merge-window.Dockerfile": ("cmd/merge-window", "merge_window_dockerfile_packages"),
    "intake-receiver.Dockerfile": ("cmd/intake-receiver", "intake_receiver_dockerfile_packages"),
}
MODULE = "COPY packages/envoy/go.mod packages/envoy/go.sum ./"
PACKAGE = re.compile(r"COPY packages/envoy/(\S+)/\*\.go \./\1/")


def faults(dockerfile, labels):
    # A label of this repository outside packages/envoy keeps its //, so no COPY line matches it.
    built = {label.partition(":")[0].removeprefix("//packages/envoy/") for label in labels.split() if label.startswith("//")}
    copied, other = set(), []
    for line in dockerfile.splitlines():
        if not line.startswith("COPY packages/envoy/") or line == MODULE:
            continue
        match = PACKAGE.fullmatch(line)
        if match:
            copied.add(match.group(1))
        else:
            other.append(f"{line}: not COPY packages/envoy/<dir>/*.go ./<dir>/")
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
                program, dockerfile, labels = read(name)
                # A query of another program, or an empty one, does not name this program.
                self.assertIn(f"//packages/envoy/{program}:", labels)
                self.assertEqual(faults(dockerfile, labels), [])

    def test_a_dockerfile_without_one_of_its_copy_lines_fails(self):
        for name in IMAGES:
            program, dockerfile, labels = read(name)
            lines = dockerfile.splitlines()
            copies = [line for line in lines if PACKAGE.fullmatch(line)]
            self.assertGreater(len(copies), 1)
            for line in copies:
                with self.subTest(dockerfile=name, removed=line):
                    kept = "\n".join(other for other in lines if other != line)
                    missing = PACKAGE.fullmatch(line).group(1)
                    self.assertEqual(faults(kept, labels), [f"{missing}: the program is built from it, and no COPY line copies it"])

    def test_a_dockerfile_with_an_extra_copy_line_fails(self):
        for name in IMAGES:
            with self.subTest(dockerfile=name):
                program, dockerfile, labels = read(name)
                extra = dockerfile.replace(MODULE, MODULE + "\nCOPY packages/envoy/internal/unused/*.go ./internal/unused/")
                self.assertEqual(faults(extra, labels), ["internal/unused: a COPY line copies it, and the program is not built from it"])

    def test_a_copy_of_a_whole_directory_or_a_package_outside_envoy_fails(self):
        program, dockerfile, labels = read("merge-window.Dockerfile")
        whole = dockerfile.replace(f"COPY packages/envoy/{program}/*.go ./{program}/", f"COPY packages/envoy/{program} ./{program}")
        self.assertEqual(faults(whole, labels + "\n//packages/clock:clock\n@org_golang_x_sys//unix:unix"), [
            "//packages/clock: the program is built from it, and no COPY line copies it",
            f"{program}: the program is built from it, and no COPY line copies it",
            f"COPY packages/envoy/{program} ./{program}: not COPY packages/envoy/<dir>/*.go ./<dir>/",
        ])
