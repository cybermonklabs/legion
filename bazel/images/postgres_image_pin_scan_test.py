"""Which PostgreSQL image references the pin scanner reports, and of which kind."""

import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

PROGRAM = Path(__file__).resolve().with_name("postgres_image_pin_scan.py")
TAGGED = "docker.io/library/postgres:18.5"
SHORT = "postgres:18.5"
NATS = "docker.io/library/nats@sha256:" + "ab" * 32
OTHER = "sha256:" + "cd" * 32
KNOWN = "sha256:4327b9fd295502f326f44153a1045a7170ddbfffed1c3829798328556cfd09e2"


class PostgresImagePinScanTest(unittest.TestCase):
    def scan(self, name: str, text: str) -> list:
        with tempfile.TemporaryDirectory() as root:
            Path(root, name).write_text(text)
            run = subprocess.run([sys.executable, "-I", PROGRAM, "report.tsv", name], cwd=root, capture_output=True,
                                 text=True)
            self.assertEqual(run.returncode, 0, run.stderr)
            rows = [line.split("\t") for line in Path(root, "report.tsv").read_text().splitlines()]
        for row in rows:
            self.assertEqual(row[0], name)
        return [(int(line), reference, kind) for _, line, reference, kind in rows]

    def test_a_pull_row_pinned_by_tag_alone(self):
        repository, tag = TAGGED.rsplit(":", 1)
        self.assertEqual(self.scan("images.MODULE.bazel", (
            'oci.pull(\n'
            '    name = "old_server",\n'
            f'    image = "{repository}",\n'
            f'    tag = "{tag}",\n'
            ')\n'
        )), [(2, TAGGED, "postgres")])

    def test_a_pull_row_with_a_tag_and_a_digest_by_its_digest(self):
        repository, tag = TAGGED.rsplit(":", 1)
        self.assertEqual(self.scan("images.MODULE.bazel", (
            'oci.pull(\n'
            '    name = "old_server",\n'
            f'    image = "{repository}",\n'
            f'    tag = "{tag}",\n'
            f'    digest = "{OTHER}",\n'
            ')\n'
        )), [(2, f"{repository}@{OTHER}", "postgres")])

    def test_the_owner_row(self):
        self.assertEqual(self.scan("images.MODULE.bazel", (
            'oci.pull(\n'
            '    name = "ci_pgvector_textsearch",\n'
            f'    digest = "{OTHER}",\n'
            '    image = "ghcr.io/cybermonklabs/legion/ci",\n'
            '    platforms = [\n'
            '        "linux/amd64",\n'
            '    ],\n'
            ')\n'
        )), [(2, f"ghcr.io/cybermonklabs/legion/ci@{OTHER}", "owner")])

    def test_the_owner_row_pinned_by_tag_alone(self):
        self.assertEqual(self.scan("images.MODULE.bazel", (
            'oci.pull(\n'
            '    name = "ci_pgvector_textsearch",\n'
            '    image = "ghcr.io/cybermonklabs/legion/ci",\n'
            '    tag = "textsearch",\n'
            ')\n'
        )), [(2, "ghcr.io/cybermonklabs/legion/ci:textsearch", "postgres")])

    def test_a_pull_row_of_another_image(self):
        self.assertEqual(self.scan("images.MODULE.bazel", (
            'oci.pull(\n'
            '    name = "ci_nats",\n'
            f'    digest = "{OTHER}",\n'
            '    image = "docker.io/library/nats",\n'
            ')\n'
            'oci.pull(\n'
            '    name = "ci_busybox",\n'
            '    image = "docker.io/library/busybox",\n'
            '    tag = "1.37",\n'
            ')\n'
        )), [(2, f"docker.io/library/nats@{OTHER}", "digest")])

    def test_a_pull_row_of_a_known_postgresql_digest(self):
        self.assertEqual(self.scan("images.MODULE.bazel", (
            'oci.pull(\n'
            '    name = "client",\n'
            f'    digest = "{KNOWN}",\n'
            '    image = "ghcr.io/cybermonklabs/legion/ci",\n'
            ')\n'
        )), [(2, f"ghcr.io/cybermonklabs/legion/ci@{KNOWN}", "postgres")])

    def test_from_with_options_and_a_stage(self):
        repository = TAGGED.rsplit(":", 1)[0]
        self.assertEqual(self.scan("old.Dockerfile", (
            f"FROM --platform=$BUILDPLATFORM {repository} AS old\n"
            f"FROM --platform=linux/amd64 {SHORT} AS tagged\n"
            f"FROM --platform=linux/amd64 --link=true {TAGGED}@{OTHER} AS pinned\n"
            "FROM postgres AS plain\n"
            "FROM postgres\n"
        )), [
            (1, repository, "postgres"),
            (2, SHORT, "postgres"),
            (3, f"{TAGGED}@{OTHER}", "postgres"),
            (4, "postgres", "postgres"),
            (5, "postgres", "postgres"),
        ])

    def test_a_digest_beside_a_postgresql_line_in_compose(self):
        self.assertEqual(self.scan("compose.yml", (
            "services:\n"
            "  nats:\n"
            f"    image: {NATS}\n"
            "  postgres:\n"
            f"    image: {TAGGED}\n"
        )), [(3, NATS, "digest"), (5, TAGGED, "postgres")])

    def test_a_digest_beside_a_postgresql_line_in_a_script(self):
        self.assertEqual(self.scan("images.sh", (
            f"nats_image={NATS}\n"
            "# The PostgreSQL server of the test.\n"
            f"server_image=ghcr.io/example/ci@{OTHER}\n"
        )), [(1, NATS, "digest"), (3, f"ghcr.io/example/ci@{OTHER}", "postgres")])

    def test_a_digest_beside_a_postgresql_stage(self):
        self.assertEqual(self.scan("two.Dockerfile", (
            f"FROM {NATS} AS nats\n"
            f"FROM {SHORT} AS db\n"
        )), [(1, NATS, "digest"), (2, SHORT, "postgres")])

    def test_a_digest_beside_a_postgresql_container(self):
        self.assertEqual(self.scan("pod.yaml", (
            "containers:\n"
            "  - name: nats\n"
            f"    image: {NATS}\n"
            "  - name: postgres\n"
            f"    image: ghcr.io/example/ci@{OTHER}\n"
            "images:\n"
            f"  - {NATS}\n"
            f"  - {TAGGED}\n"
        )), [
            (3, NATS, "digest"),
            (5, f"ghcr.io/example/ci@{OTHER}", "postgres"),
            (7, NATS, "digest"),
            (8, TAGGED, "postgres"),
        ])

    def test_a_known_postgresql_digest(self):
        self.assertEqual(self.scan("image.txt", f"ghcr.io/cybermonklabs/legion/ci@{KNOWN}\n"),
                         [(1, f"ghcr.io/cybermonklabs/legion/ci@{KNOWN}", "postgres")])

    def test_a_digest_with_postgresql_context_on_its_own_declaration(self):
        for name, text, line in (
            ("own-line.sh", f"POSTGRES_IMAGE=ghcr.io/example/ci@{OTHER}\n", 1),
            ("camel.go", f'const defaultPostgresImage = "ghcr.io/example/ci@{OTHER}"\n', 1),
            ("comment.sh", f"# PostgreSQL\nimage=ghcr.io/example/ci@{OTHER}\n", 2),
            ("comment.Dockerfile", f"# The PostgreSQL server of the e2e run.\nFROM ghcr.io/example/ci@{OTHER} AS db\n", 2),
            ("service.yml", f"services:\n  postgres-acceptance:\n    image: ghcr.io/example/ci@{OTHER}\n", 3),
            ("sibling.yml", (
                "runtime:\n  kubernetes:\n    namespace: legion\n"
                f"    image: ghcr.io/example/worker@{OTHER}\n"
                "    storage_class: gp2\n    session_store: postgres\n"
            ), 4),
            ("container.yaml", f"initContainers:\n  - name: postgres\n    image: ghcr.io/example/ci@{OTHER}\n", 3),
            ("item.yaml", f"steps:\n  - image: ghcr.io/example/ci@{OTHER}\n    name: postgres\n", 2),
            ("far-name.yaml", (
                f"containers:\n  - image: ghcr.io/example/ci@{OTHER}\n"
                "    imagePullPolicy: IfNotPresent\n    args: [-c, fsync=off]\n    name: postgres\n"
            ), 2),
            ("key-comment.yml", f"services:\n  db: # PostgreSQL fixture\n    image: ghcr.io/example/ci@{OTHER}\n", 3),
            ("next-line.go", f'const defaultPostgresImage =\n\t"ghcr.io/example/ci@{OTHER}"\n', 2),
            ("continued.sh", f"postgres_image=\\\n  ghcr.io/example/ci@{OTHER}\n", 2),
        ):
            with self.subTest(name=name):
                rows = self.scan(name, text)
                self.assertEqual([(number, kind) for number, _, kind in rows], [(line, "postgres")])

    def test_a_far_setting_of_a_section_is_not_the_image_declaration(self):
        self.assertEqual(self.scan("config.yml", (
            "runtime:\n"
            "  kubernetes:\n"
            f"    image: ghcr.io/example/worker@{OTHER}\n"
            "    namespace: legion\n"
            "    storage_class: gp2\n"
            "    session_store: postgres\n"
        )), [(3, f"ghcr.io/example/worker@{OTHER}", "digest")])

    def test_a_continued_line_takes_only_the_context_of_what_it_continues(self):
        self.assertEqual(self.scan("run.sh", (
            "docker run --name bus \\\n"
            f"  {NATS}\n"
            "echo postgres\n"
        )), [(2, NATS, "digest")])

    def test_a_postgresql_repository_with_a_tag(self):
        tagged = (
            "postgres:18",
            "docker.io/library/postgres:18.5-alpine",
            "ghcr.io/example/postgres-fixture:custom",
            "docker.io/pgvector/pgvector:pg18",
        )
        text = f"docker run --rm {tagged[0]}\nimage: {tagged[1]}\nFROM {tagged[2]}\ndocker pull {tagged[3]}\n"
        self.assertEqual(self.scan("run.sh", text), [(number, reference, "postgres") for number, reference in enumerate(tagged, 1)])

    def test_image_lines(self):
        self.assertEqual(self.scan("compose.yaml", (
            "services:\n"
            "  db:\n"
            "    image: postgres\n"
            "  vector:\n"
            "    image: 'docker.io/pgvector/pgvector'\n"
            "  bus:\n"
            "    image: docker.io/library/nats:2.10\n"
            "steps:\n"
            "  - image: docker.io/library/postgres\n"
        )), [
            (3, "postgres", "postgres"),
            (5, "docker.io/pgvector/pgvector", "postgres"),
            (9, "docker.io/library/postgres", "postgres"),
        ])

    def test_an_opaque_tag_takes_the_context_of_its_own_declaration(self):
        self.assertEqual(self.scan("settings.yml", (
            "database:\n"
            "  service: PostgreSQL\n"
            "  image: registry.example/fixtures/service:18.6\n"
            "bus:\n"
            "  image: registry.example/fixtures/bus:2.10\n"
            "postgres:\n"
            "  port: 5432\n"
        )), [(3, "registry.example/fixtures/service:18.6", "postgres")])


if __name__ == "__main__":
    unittest.main()
