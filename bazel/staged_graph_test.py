"""staged_graph() in scratch repositories, with the graphs and the variables that
.github/scripts/ci-graph.sh makes there over a stand-in Bazel: the graph of the checkout's tree,
with the digests ci-graph.sh --env gives, is read; an unset graph, an unset digest, a tree digest of
another tree, an input digest of other bytes, a graph of another tree, a graph with no tree record
and a missing graph are each refused, naming what is missing or differs."""

import os
import shutil
import subprocess
import tempfile
import unittest
from unittest import mock

from staged_graph import StagedGraphRefused, staged_graph

CI_GRAPH = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", ".github", "scripts", "ci-graph.sh")
RULE = '{"type":"RULE","rule":{"name":"//a:one","ruleClass":"sh_test"}}'


class StagedGraphTest(unittest.TestCase):
    def setUp(self):
        work = tempfile.mkdtemp(dir=os.environ.get("TEST_TMPDIR"))
        self.addCleanup(shutil.rmtree, work)
        self.work = work
        bazel = os.path.join(work, "bazel")
        with open(bazel, "w") as stub:
            stub.write(f"#!/usr/bin/env bash\necho '{RULE}'\n")
        os.chmod(bazel, 0o755)
        environment = mock.patch.dict(os.environ, {
            "PATH": os.environ["PATH"], "HOME": work, "BAZEL": bazel,
            "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_AUTHOR_NAME": "staged-graph-test", "GIT_AUTHOR_EMAIL": "staged-graph-test@example.invalid",
            "GIT_COMMITTER_NAME": "staged-graph-test", "GIT_COMMITTER_EMAIL": "staged-graph-test@example.invalid",
        }, clear=True)
        environment.start()
        self.addCleanup(environment.stop)
        self.repo = os.path.join(work, "repo")
        os.mkdir(self.repo)
        self.addCleanup(os.chdir, os.getcwd())
        os.chdir(self.repo)
        self.git("init", "-q")
        self.commit("one")

    def git(self, *args):
        return subprocess.run(["git", *args], check=True, capture_output=True, text=True).stdout.strip()

    def commit(self, text):
        """A commit of the repository with BUILD.bazel holding the text, and its tree."""
        with open("BUILD.bazel", "w") as build:
            build.write(f"# {text}\n")
        self.git("add", "-A")
        self.git("commit", "-qm", text)
        return self.git("rev-parse", "HEAD^{tree}")

    def graph(self, name):
        """The path of the graph ci-graph.sh writes of the checkout's tree."""
        path = os.path.join(self.work, f"{name}.jsonl")
        subprocess.run([CI_GRAPH, path], check=True, capture_output=True)
        return path

    def env_of(self, graph):
        """What ci-graph.sh --env gives for the graph in the checkout, by name."""
        made = subprocess.run([CI_GRAPH, "--env", graph], check=True, capture_output=True, text=True).stdout
        return dict(line.split("=", 1) for line in made.splitlines())

    def stage(self, graph):
        os.environ.update(self.env_of(graph))

    def assertRefused(self, message):
        with self.assertRaises(StagedGraphRefused) as refused:
            staged_graph()
        self.assertIn(message, str(refused.exception))

    def test_the_graph_of_this_tree_with_its_digests_is_read(self):
        graph = self.graph("g")
        self.stage(graph)
        self.assertEqual(staged_graph(), graph)

    def test_an_unset_graph_is_refused(self):
        self.stage(self.graph("g"))
        del os.environ["CI_SIZE_GRAPH"]
        self.assertRefused("CI_SIZE_GRAPH is not set")

    def test_an_unset_digest_is_refused(self):
        graph = self.graph("g")
        for name in ("CI_SIZE_TREE_DIGEST", "CI_SIZE_INPUT_DIGEST"):
            with self.subTest(name=name):
                self.stage(graph)
                del os.environ[name]
                self.assertRefused(f"{name} is not set")

    def test_a_tree_digest_of_another_tree_is_refused(self):
        old = self.env_of(self.graph("old"))["CI_SIZE_TREE_DIGEST"]
        self.commit("two")
        graph = self.graph("new")
        self.stage(graph)
        new = os.environ["CI_SIZE_TREE_DIGEST"]
        self.assertNotEqual(old, new)
        os.environ["CI_SIZE_TREE_DIGEST"] = old
        self.assertRefused(f"CI_SIZE_TREE_DIGEST is {old}, but ci-graph.sh --env gives {new} for this checkout and {graph}")

    def test_an_input_digest_of_other_bytes_is_refused(self):
        graph = self.graph("g")
        self.stage(graph)
        old = os.environ["CI_SIZE_INPUT_DIGEST"]
        with open(graph, "a") as changed:
            changed.write(RULE.replace("//a:one", "//a:two") + "\n")
        new = self.env_of(graph)["CI_SIZE_INPUT_DIGEST"]
        self.assertRefused(f"CI_SIZE_INPUT_DIGEST is {old}, but ci-graph.sh --env gives {new} for this checkout and {graph}")

    def test_a_graph_of_another_tree_is_refused(self):
        old = self.git("rev-parse", "HEAD^{tree}")
        graph = self.graph("old")
        new = self.commit("two")
        self.stage(graph)
        self.assertRefused(f"{graph} is the graph of tree {old}, not of this checkout's tree {new}")

    def test_a_graph_with_no_tree_record_is_refused(self):
        graph = os.path.join(self.work, "rules.jsonl")
        with open(graph, "w") as rules:
            rules.write(RULE + "\n")
        self.stage(graph)
        self.assertRefused(f"{graph} is the graph of tree (no tree record)")

    def test_a_missing_graph_is_refused(self):
        graph = os.path.join(self.work, "none.jsonl")
        self.stage(graph)
        self.assertRefused(f"{graph} is the graph of tree (no tree record)")


if __name__ == "__main__":
    unittest.main()
