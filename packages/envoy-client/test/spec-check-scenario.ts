import { cpSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { Checkout } from "./ci-report-step";
import type { CIResultsStack } from "./ci-results-stack";

// The scenario of The Spec that ci-report.live.test.ts hands `spec-check state --json`, the graph
// logic's own command (specgraph.Derive), to read the state of one check over the rows Dispatch
// stored: probeStates writes each file of spec-check's scenario format (approved.json,
// history.json, ties.json, results.json, jobs.json, uncited.json, subjects.json and files/) and
// runs the command over them, so a change to that format changes this writer too.
// Test-only: nothing outside this package's tests imports it.

/** What `probeStates` reads of the suite that runs it, each under the suite's own name. */
export interface ScenarioSuite {
  /** The suite's scratch directory: each scenario is written under its scenarios/. */
  readonly work: string;
  /** The spec-check binary the suite's `beforeAll` found or built. */
  readonly specCheck: () => string;
  /** The spec files of the scenario: one check, PROBE, of the job JOB. */
  readonly SPEC_WITHOUT_SECOND: string;
  readonly JOB: string;
  readonly PROBE: string;
  /** The running stack, whose Dispatch holds the rows. */
  readonly running: () => CIResultsStack;
}

/** One commit of the scenario of `probeStates`: its checkout, and the legs of each run of JOB
 *  that ended there, [""] for a job of no matrix and [] for a commit where no run of JOB ran. */
export interface Subject {
  readonly checkout: Checkout;
  readonly ended: readonly string[];
}

/** `probeStates` over the suite's own helpers and constants. */
export function probeStatesOf({
  work,
  specCheck,
  SPEC_WITHOUT_SECOND,
  JOB,
  PROBE,
  running,
}: ScenarioSuite) {
  /** The state of PROBE at each commit of `subjects`, by commit, as the graph logic derives it:
   *  `spec-check state --json` (specgraph.Derive) over a scenario of The Spec whose runs are the
   *  rows that Dispatch stored at those commits, each as Dispatch stored it. Dispatch holds
   *  nothing else that the derivation reads yet, so the rest is written here, each part so that
   *  it allows true: the approved text of the check, the text that the files at each commit
   *  hold, approved before any row; a failing example of the check that caught its fault,
   *  planted on each commit by an agent that did not write the test; a history where each commit
   *  after the first is a child of the first that changes a file of the check's tie, so that no
   *  rule of carry counts a pass of one commit at another; and the runs of JOB that ended. A row
   *  whose words the approved text does not hold throws, since no approved version holds them. */
  async function probeStates(
    name: string,
    subjects: readonly [Subject, ...Subject[]]
  ): Promise<Record<string, unknown>> {
    const dir = join(work, "scenarios", name);
    const approvedAt = "2026-01-01T00:00:00Z";
    const code = "probe/probe.go";
    const spec = readFileSync(join(SPEC_WITHOUT_SECOND, "probe.yaml"), "utf8");
    const listed = Bun.spawnSync([
      specCheck(),
      "checks",
      "--dir",
      SPEC_WITHOUT_SECOND,
      "--job",
      JOB,
    ]);
    if (listed.exitCode !== 0) throw new Error(`spec-check checks: ${listed.stderr.toString()}`);
    const digest = (
      JSON.parse(listed.stdout.toString()) as { id: string; procedure_sha256: string }[]
    ).find((check) => check.id === PROBE)?.procedure_sha256;

    const rows = (
      await Promise.all(subjects.map(({ checkout }) => running().results(checkout.sha)))
    ).flat();
    const runs = rows.map(({ seq, attestation: { subject, predicate } }) => {
      if (predicate.procedure_digest !== digest) {
        throw new Error(`row ${seq} holds words the approved text does not hold`);
      }
      return {
        check: predicate.check,
        check_version: 1,
        kind: "run",
        outcome: predicate.verdict,
        commit: subject[0]?.digest.gitCommit,
        job: predicate.job,
        leg: predicate.leg,
        attempt: predicate.run.attempt,
        at: predicate.recorded_at,
        seq,
      };
    });
    const faults = subjects.map(({ checkout }, index) => ({
      check: PROBE,
      check_version: 1,
      kind: "failing_example",
      outcome: "fail",
      commit: `fault-on-${checkout.sha}`,
      planted_on: checkout.sha,
      fault_paths: [code],
      job: JOB,
      leg: "",
      attempt: 1,
      at: "2026-01-02T00:00:00Z",
      seq: index + 1,
      fault_author: "an-agent-of-faults",
      test_authors: ["the-agent-of-the-test"],
    }));
    const first = subjects[0].checkout.sha;
    const json = (file: string, value: unknown) =>
      writeFileSync(join(dir, file), `${JSON.stringify(value, null, 2)}\n`);
    mkdirSync(dir, { recursive: true });
    json("approved.json", {
      nodes: spec.split(/^(?=---\n)/m).map((document) => ({
        id: /^id: (.*)$/m.exec(document)?.[1],
        removed: false,
        partly_checked: false,
        versions: [{ version: 1, at: approvedAt, document }],
      })),
    });
    json("history.json", {
      commits: subjects.map(({ checkout }, index) => ({
        id: checkout.sha,
        ...(index === 0 ? {} : { parent: first }),
        files: { [code]: `${index + 1}`, "probe/probe_test.go": "1" },
      })),
    });
    json(
      "ties.json",
      Object.fromEntries(subjects.map(({ checkout }) => [checkout.sha, { [PROBE]: ["probe/*"] }]))
    );
    json("results.json", [...runs, ...faults]);
    json(
      "jobs.json",
      subjects.flatMap(({ checkout, ended }) =>
        ended.map((leg) => ({ job: JOB, leg, commit: checkout.sha, ended: true }))
      )
    );
    json("uncited.json", {});
    // The present the states are derived at: the time of the newest result the scenario holds,
    // compared to the millisecond, and not the clock, so two runs over the same rows write the
    // same scenario. specgraph refuses a subject with no now, and reads now only against a check's
    // time limit (checkstate.go); PROBE has none, so the states do not depend on its value.
    const now = [...runs, ...faults].reduce((newest, result) =>
      Date.parse(result.at) > Date.parse(newest.at) ? result : newest
    ).at;
    json(
      "subjects.json",
      subjects.map(({ checkout }) => ({ commit: checkout.sha, branch: "topic/fixture-job", now }))
    );
    for (const { checkout } of subjects) {
      mkdirSync(join(dir, "files", checkout.sha), { recursive: true });
      cpSync(
        join(SPEC_WITHOUT_SECOND, "probe.yaml"),
        join(dir, "files", checkout.sha, "probe.yaml")
      );
    }

    const derived = Bun.spawnSync([specCheck(), "state", "--scenario", dir, "--json"]);
    if (derived.exitCode !== 0) {
      throw new Error(`spec-check state exited ${derived.exitCode}: ${derived.stderr.toString()}`);
    }
    const states = JSON.parse(derived.stdout.toString()) as {
      subject: { commit: string };
      checks: { id: string }[];
    }[];
    return Object.fromEntries(
      states.map(({ subject, checks }) => [subject.commit, checks.find(({ id }) => id === PROBE)])
    );
  }

  return probeStates;
}
