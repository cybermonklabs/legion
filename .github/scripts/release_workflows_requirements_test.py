import hashlib
import json
import os
import re
import subprocess

from release_workflows_test import (
    FAMILIES,
    LEGION_GROUPS,
    LISTENER_DIGEST,
    LISTENER_IMAGE,
    LISTENER_INDEX,
    PLUGIN_GROUPS,
    SCRIPTS,
    ReleaseWorkflowTestCase,
    WorkflowRun,
    load_workflow,
    rendered,
)


NAME = "dispatch-requirements.json"
BOUND = f"requirements/{NAME}"
PREDICATE = "https://github.com/cybermonklabs/legion/dispatch-requirements/v1"
SOURCE = "1" * 40
OTHER_GROUPS = (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, "infra", "nats")
PROGRAMS = [{"program": name, "unset": [], "needs": [{"act": "publish", "subject": "example.>"}]}
            for name in ("envoy-dispatch", "envoy-listener")]


def one_step(what, wanted):
    """The publisher's only step that wanted accepts."""
    steps = load_workflow("release-envoy-listener.yaml")["jobs"]["publish"]["steps"]
    found = [step for step in steps if wanted(step)]
    assert len(found) == 1, f"{len(found)} steps {what}, not 1"
    return steps.index(found[0]), found[0]


def named(name):
    return one_step(f"are named {name}", lambda step: step.get("name") == name)


def attestation():
    return one_step("attest the Dispatch requirements", lambda step: step.get("with", {}).get("predicate-path") == BOUND)


def shell(step, root, env):
    return subprocess.run(["bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", step["run"]],
                          cwd=root, env=os.environ | env, capture_output=True, text=True)


def index_of(*platforms):
    return json.dumps({"schemaVersion": 2, "manifests": [
        {"digest": digest, "platform": {"os": system, "architecture": arch}} for system, arch, digest in platforms]})


def digest_of(index):
    return "sha256:" + hashlib.sha256(index.encode()).hexdigest()


def altered(**change):
    return [PROGRAMS[0], PROGRAMS[1] | change]


class ReleaseWorkflowsRequirementsTest(ReleaseWorkflowTestCase):
    """Each envoy image that main pushes carries the Dispatch requirements of its own commit and digest, and a fault in
    them withholds the Listener's tags and release, and no other product's."""

    def for_each_push(self, name, check, **options):
        """Check a run whose push releases a version of the Listener, and one whose push does not."""
        for versioned in (True, False):
            with self.subTest(name=name, versioned=versioned):
                world = self.world(f"{name}-{versioned}")
                check(WorkflowRun(name, world, skipped=() if versioned else ["legion_envoy"], **options), versioned)

    def test_a_push_attests_its_own_list_before_it_tags_the_listener(self):
        def attested(run, versioned):
            run.assert_published(*OTHER_GROUPS, "listener", *(["listener_version"] if versioned else []))
            rows = run.ledger()
            self.assertIn(("toolchain", "dispatch_requirements_build", run.sha), rows, "the list is not built from the pushed commit")
            self.assertIn(("attest", LISTENER_IMAGE, PREDICATE), rows, "the push does not attest the list")
            for part, kind in (("", [PREDICATE]), ("-merge-window", []), ("-intake-receiver", [])):
                attest, tag = ("attest", LISTENER_IMAGE + part, *kind), ("image", f"{LISTENER_IMAGE}{part}:{run.sha}")
                self.assertIn(attest, rows)
                self.assertLess(rows.index(attest), rows.index(tag), f"{LISTENER_IMAGE}{part} is tagged before it is attested")

        self.for_each_push("whole", attested)

    def test_a_faulty_list_withholds_the_listener_and_nothing_else(self):
        attest, _ = attestation()

        def of_another_commit(files):
            return {NAME: json.dumps(json.loads(files[NAME]) | {"source_commit": "3" * 40}).encode()}

        def withheld(run, _):
            run.assert_published(*OTHER_GROUPS, "listener_withheld")
            self.assertEqual(run.job_results["envoy_publish/publish"]["result"], "failure", "the push hides the fault")

        for name, options in (
            ("not-built", dict(failures=["dispatch_requirements_build"])),
            ("built-by-a-failed-job", dict(failures=["dispatch_requirements_build:Check this job holds no credential (tripwire)"])),
            ("lost", dict(plant={"dispatch-requirements": lambda _: {}})),
            ("of-another-commit", dict(plant={"dispatch-requirements": of_another_commit})),
            ("not-attested", dict(failures=[f"envoy_publish/publish:#{attest}"])),
        ):
            self.for_each_push(name, withheld, **options)

    def test_a_superseded_source_publishes_no_listener_and_does_not_fail(self):
        named("Check that this push built its Dispatch requirements")
        prefix, version, *_ = FAMILIES["legion_envoy"]
        tag = prefix + version.rsplit(".", 1)[0] + ".99"
        for name, failures in (("superseded", []), ("superseded-and-not-built", ["dispatch_requirements_build"])):
            with self.subTest(name=name):
                world = self.world(name)
                sha, newer = world.source_sha, world.commit()
                world.tag(tag, newer)
                world.set_release(tag)
                run = WorkflowRun(name, world, sha=sha, failures=failures)
                run.assert_published(*OTHER_GROUPS)
                self.assertEqual(run.ledger("failure"), [], "a source that a newer release supersedes fails in the steps of the list")
                self.assertEqual(run.results["envoy_publish"]["result"], "success", "a push that a newer release supersedes is not green")
                self.assertNotIn(("attest", LISTENER_IMAGE, PREDICATE), run.ledger("attest"))

    def test_only_a_list_of_this_commit_and_this_image_is_bound(self):
        _, step = named("Bind the Dispatch requirements to the published image")
        document = self.work / BOUND
        document.parent.mkdir()

        def bind(commit=SOURCE, digest=LISTENER_DIGEST, index=LISTENER_INDEX, **change):
            unbound = json.dumps({"schema": 1, "source_commit": SOURCE, "programs": PROGRAMS} | change)
            document.write_text(unbound)
            context = {"steps": {"image": {"outputs": {"name": LISTENER_IMAGE}}, "listener": {"outputs": {"digest": digest}}}}
            result = shell(step, self.work, {
                "PATH": f"{self.fixtures.seed / 'bin'}:{os.environ['PATH']}", "GITHUB_SHA": commit, "FIXTURE_INDEX": index,
                "RUNNER_TEMP": str(self.work), **{name: rendered(value, context) for name, value in step["env"].items()}})
            return result, unbound

        amd64, arm64, unknown = ("sha256:" + digit * 64 for digit in "456")
        other = index_of(("linux", "amd64", arm64), ("linux", "arm64", amd64))
        unnamed = index_of(("unknown", "unknown", unknown))
        for case, fault in {
            "another commit's requirements": {"source_commit": "3" * 40},
            "a build of another commit": {"commit": "3" * 40},
            "another image's digest": {"digest": digest_of(other)},
            "another image's index": {"index": other},
            "another schema": {"schema": 2},
            "no digest": {"digest": ""},
            "an index of no platform": {"digest": digest_of(unnamed), "index": unnamed},
            "requirements of no program": {"programs": []},
            "requirements of one program": {"programs": PROGRAMS[:1]},
            "programs that are no list": {"programs": {"first": PROGRAMS[0], "second": PROGRAMS[1]}},
            "a program of no needs": {"programs": altered(needs=[])},
            "a program whose needs are missing": {"programs": altered(needs=None)},
            "a program whose settings are missing": {"programs": altered(unset=None)},
            "a need of an unknown act": {"programs": altered(needs=[{"act": "request", "subject": "example.>"}])},
            "a need of no subject": {"programs": altered(needs=[{"act": "publish"}])},
            "a need of an unknown sign-in": {"programs": altered(needs=[{"act": "publish", "subject": "example.>", "sign_in": "other"}])},
        }.items():
            with self.subTest(case=case):
                result, unbound = bind(**fault)
                self.assertNotIn(result.returncode, (0, 127), f"the release accepts {case}")
                self.assertEqual(document.read_text(), unbound, f"the release changes {case}")
        result, unbound = bind()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(document.read_text()), json.loads(unbound) | {"image": {
            "repository": LISTENER_IMAGE, "digest": LISTENER_DIGEST,
            "platforms": [{"platform": "linux/amd64", "digest": amd64}, {"platform": "linux/arm64", "digest": arm64}]}})

    def test_the_list_is_attested_to_the_exact_image(self):
        attest, step = attestation()
        self.assertTrue(step["uses"].startswith("actions/attest-build-provenance@"), step["uses"])
        self.assertEqual(step["with"], {
            "subject-name": "${{ steps.image.outputs.name }}", "subject-digest": "${{ steps.listener.outputs.digest }}",
            "predicate-type": PREDICATE, "predicate-path": BOUND})
        released, step = one_step("attest the released copy of the Dispatch requirements",
                                  lambda step: BOUND in step.get("with", {}).get("subject-path", "").split())
        published, publish = named("Publish the Listener archives and Dispatch grant")
        self.assertLess(attest, released)
        self.assertLess(released, published)
        self.assertEqual(step["if"], publish["if"])
        # The other tests run a stand-in for this script. release-registry-image.test.sh runs the script and refuses every
        # write but to a digest, and reads only the first --tag of a command. Neither sees a write that hides its own failure.
        script = (SCRIPTS / "release-publish-index.sh").read_text()
        self.assertEqual(re.findall(r"(?<![\w-])(?:--tag|-t)[\s=]+(\S+)", script), ['"$image@$digest"'],
                         "release-publish-index.sh tags an image by more than its digest, before its list is attested")

    def test_a_second_attempt_moves_no_tag(self):
        _, others = named("Tag the attested merge-window and intake-receiver indexes")
        _, listener = named("Tag the attested Listener index")
        docker, tags = self.work / "bin/docker", self.work / "tags"
        docker.parent.mkdir()
        docker.write_text('#!/bin/bash\n[ "$1 $2 $3 $4" = "buildx imagetools create --tag" ] && printf \'%s %s\\n\' "$5" "$6" >> "$TAGS"\n')
        docker.chmod(0o755)
        digests = {name: "sha256:" + digit * 64 for name, digit in (("listener", "7"), ("merge_window", "8"), ("intake", "9"))}

        def tagged(signed):
            tags.write_text("")
            context = {"steps": {"image": {"outputs": {"name": LISTENER_IMAGE}}} | {
                name: {"outputs": {"digest": digest, "signed": signed}} for name, digest in digests.items()}}
            for step in (others, listener):
                result = shell(step, self.work, {
                    "PATH": f"{docker.parent}:{os.environ['PATH']}", "GITHUB_SHA": SOURCE, "TAGS": str(tags),
                    **{name: rendered(value, context) for name, value in step["env"].items()}})
                self.assertEqual(result.returncode, 0, result.stderr)
            return tags.read_text().splitlines()

        self.assertEqual(tagged("false"), [
            f"{LISTENER_IMAGE}{part}:{SOURCE} {LISTENER_IMAGE}{part}@{digests[name]}"
            for part, name in (("-merge-window", "merge_window"), ("-intake-receiver", "intake"), ("", "listener"))])
        self.assertEqual(tagged("true"), [], "a second attempt tags again what the first one tagged")

    def test_a_release_ships_the_bound_list(self):
        _, publish = named("Publish the Listener archives and Dispatch grant")
        assets, shipped = self.work / "assets", self.work / "shipped"
        assets.mkdir()
        (self.work / BOUND).parent.mkdir()
        (self.work / BOUND).write_text("the bound list")
        for name in ("legion-envoy-amd64.tar.gz", "dispatch-grant.json"):
            (assets / name).write_text(name)
        create = self.work / ".github/scripts/release-create.sh"
        create.parent.mkdir(parents=True)
        create.write_text('#!/bin/sh\nmkdir "$SHIPPED"\nshift 2\ncp -- "$@" "$SHIPPED"\n')
        create.chmod(0o755)
        result = shell(publish, self.work, {"GITHUB_WORKSPACE": str(self.work), "VERSION": "1.2.3", "SHIPPED": str(shipped)})
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue((shipped / NAME).is_file(), "the release lacks the Dispatch requirements")
        self.assertEqual((shipped / NAME).read_text(), "the bound list")
        self.assertEqual((shipped / "dispatch-grant.json").read_text(), "dispatch-grant.json")
        subprocess.run(["sha256sum", "--check", "--quiet", "SHA256SUMS"], cwd=shipped, check=True)
        self.assertIn(NAME, (shipped / "SHA256SUMS").read_text())
