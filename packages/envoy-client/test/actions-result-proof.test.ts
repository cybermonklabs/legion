import { describe, expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled } from "@legion/test-fixtures/wait";
import {
  audienceEnvironment,
  claimChecks,
  forgeActionsToken,
  PROBE_OUTCOMES,
  type ProbeContext,
  type ProofOptions,
  proofAudience,
  proofOptions,
  requireProbeOutcome,
  requireStoredProbe,
} from "./actions-result-proof";
import {
  CANDIDATE_START_BOUND_MS,
  candidateDeadline,
  reportCandidateStartFailure,
} from "./candidate-start";
import { PartNotReady, untilStopped } from "./envoy-stack";
import { GITHUB_ACTIONS_ISSUER } from "./fake-github-actions";

const A = "a1".repeat(20);
const B = "b2".repeat(20);
const C = "c3".repeat(20);
const REPOSITORY = "example-org/probe";
const DEEP = ".github/workflows/formal-models-deep-jobs.yaml";
const AUDIENCE = "proof-only";
/** A candidate's DISPATCH_SERVER_URL, the audience when --audience is omitted. */
const SERVER_URL = "http://127.0.0.1:43210";
const options: ProofOptions = {
  driverCheckout: "/driver",
  driverCommit: "d4".repeat(20),
  candidateCheckout: "/candidate",
  candidateCommit: "e5".repeat(20),
  repository: REPOSITORY,
  sandboxCommit: B,
  checkedAncestor: A,
  check: "probe-result",
  context: "standalone",
  receipt: "/output/receipt.json",
  audience: AUDIENCE,
  defaultBranch: "main",
  negativeRef: "refs/heads/proof/negative",
  negativeCommit: C,
  localForged: false,
};

const baseClaims = {
  iss: GITHUB_ACTIONS_ISSUER as typeof GITHUB_ACTIONS_ISSUER,
  aud: AUDIENCE,
  repository: REPOSITORY,
  workflow_ref: `${REPOSITORY}/${DEEP}@refs/heads/main`,
  workflow_sha: B,
  job_workflow_ref: `${REPOSITORY}/${DEEP}@refs/heads/main`,
  job_workflow_sha: B,
  ref: "refs/heads/main",
  sha: B,
  event_name: "workflow_dispatch",
  run_id: "1234",
  run_attempt: "2",
  check_run_id: "5678",
  runner_environment: "github-hosted",
  exp: Math.floor(Date.now() / 1000) + 300,
};

const ARGUMENTS = [
  "--driver-checkout",
  options.driverCheckout,
  "--driver-commit",
  options.driverCommit,
  "--candidate-checkout",
  options.candidateCheckout,
  "--candidate-commit",
  options.candidateCommit,
  "--repository",
  REPOSITORY,
  "--sandbox-commit",
  B,
  "--checked-ancestor",
  A,
  "--check",
  options.check,
  "--receipt",
  options.receipt,
];

describe("Actions result proof contract", () => {
  test("all seven probes keep their fixed status, code and complete row transition", () => {
    expect(PROBE_OUTCOMES).toEqual({
      standalone: { status: 201, code: null },
      nonancestor: { status: 403, code: "COMMIT_NOT_THE_CHECK_RUNS" },
      offdefault: { status: 403, code: "WORKFLOW_NOT_CI" },
      reusable: { status: 403, code: "RUN_EVENT_REFUSED" },
      "other-workflow": { status: 403, code: "RUN_EVENT_REFUSED" },
      "checkrun-mismatch": { status: 403, code: "CHECK_RUN_NOT_THE_RUNS" },
      "forged-token": { status: 401, code: "ACTIONS_TOKEN_INVALID" },
    });
    for (const context of Object.keys(PROBE_OUTCOMES) as ProbeContext[]) {
      const expected = PROBE_OUTCOMES[context];
      const after = context === "standalone" ? 1 : 0;
      expect(() => requireProbeOutcome(context, expected, 0, after)).not.toThrow();
      expect(() => requireProbeOutcome(context, expected, 1, after)).toThrow("row count");
      expect(() => requireProbeOutcome(context, expected, 0, after + 1)).toThrow("row count");
      expect(() =>
        requireProbeOutcome(context, { status: 503, code: expected.code }, 0, after)
      ).toThrow("status or code");
      expect(() =>
        requireProbeOutcome(
          context,
          { status: expected.status, code: "UNRELATED_REFUSAL" },
          0,
          after
        )
      ).toThrow("status or code");
    }
  });

  test("a refusal cannot pass with a different genuine workflow, event, ref or reporting commit", () => {
    for (const context of Object.keys(PROBE_OUTCOMES) as ProbeContext[]) {
      const configured = { ...options, context };
      const ref = context === "offdefault" ? options.negativeRef : "refs/heads/main";
      const caller =
        context === "other-workflow" ? ".github/workflows/formal-models-other-manual.yaml" : DEEP;
      const job =
        context === "reusable" ? ".github/workflows/formal-models-deep-called.yaml" : caller;
      const claims = {
        ...baseClaims,
        ref: ref ?? "",
        sha: context === "offdefault" ? C : B,
        workflow_ref: `${REPOSITORY}/${caller}@${ref}`,
        job_workflow_ref: `${REPOSITORY}/${job}@${ref}`,
      };
      expect(Object.values(claimChecks(configured, claims, AUDIENCE)).every(Boolean)).toBe(true);
      expect(
        claimChecks(configured, { ...claims, event_name: "schedule" }, AUDIENCE).event_is_manual
      ).toBe(false);
      expect(
        claimChecks(configured, { ...claims, workflow_ref: "another/workflow@ref" }, AUDIENCE)
          .workflow_matches_context
      ).toBe(false);
      expect(
        claimChecks(configured, { ...claims, job_workflow_ref: "another/job@ref" }, AUDIENCE)
          .job_workflow_matches_context
      ).toBe(false);
      expect(
        claimChecks(configured, { ...claims, sha: A }, AUDIENCE).reporting_commit_matches
      ).toBe(false);
      expect(
        claimChecks(configured, { ...claims, ref: "refs/heads/unrelated" }, AUDIENCE)
          .ref_matches_context
      ).toBe(false);
      expect(
        claimChecks(configured, { ...claims, aud: "wrong-audience" }, AUDIENCE).audience_matches
      ).toBe(false);
      expect(claimChecks(configured, { ...claims, exp: 0 }, AUDIENCE).token_is_current).toBe(false);
      expect(Object.keys(claimChecks(configured, claims, AUDIENCE)).sort()).toEqual([
        "audience_matches",
        "check_run_id_present",
        "configured_ancestor_differs_from_reporting",
        "event_is_manual",
        "issuer_is_github",
        "job_workflow_commit_present",
        "job_workflow_matches_context",
        "ref_matches_context",
        "reporting_commit_matches",
        "repository_matches",
        "run_attempt_present",
        "run_id_present",
        "runner_environment_present",
        "token_is_current",
        "workflow_commit_present",
        "workflow_matches_context",
      ]);
    }
  });

  test("the configured ancestor check records inequality, not an ancestry claim", () => {
    expect(
      claimChecks(options, baseClaims, AUDIENCE).configured_ancestor_differs_from_reporting
    ).toBe(true);
    expect(
      claimChecks(options, { ...baseClaims, sha: A }, AUDIENCE)
        .configured_ancestor_differs_from_reporting
    ).toBe(false);
  });

  test("the audience check compares the token with the resolved audience, not the option", () => {
    const atServer = { ...baseClaims, aud: SERVER_URL };
    expect(claimChecks(options, atServer, SERVER_URL).audience_matches).toBe(true);
    expect(claimChecks(options, baseClaims, SERVER_URL).audience_matches).toBe(false);
    expect(claimChecks(options, atServer, AUDIENCE).audience_matches).toBe(false);
  });

  test("without --audience the token's audience is the candidate's DISPATCH_SERVER_URL", () => {
    const omitted = proofOptions([...ARGUMENTS, "--probe-context", "forged-token"]);
    expect(omitted).not.toHaveProperty("audience");
    expect(omitted?.audience).toBeUndefined();
    expect(audienceEnvironment(omitted?.audience)).toEqual({});
    expect(proofAudience(omitted?.audience, SERVER_URL)).toBe(SERVER_URL);
    for (const empty of [["--audience", ""], ["--audience="]]) {
      expect(() => proofOptions([...ARGUMENTS, "--probe-context", "standalone", ...empty])).toThrow(
        "audience must not be empty"
      );
    }
    expect(
      proofOptions([...ARGUMENTS, "--probe-context", "standalone", "--audience", AUDIENCE])
    ).toMatchObject({ audience: AUDIENCE });
  });

  test("an explicit http(s) origin audience is also a served origin", () => {
    for (const [given, origin] of [
      ["https://dispatch.example.test", "https://dispatch.example.test"],
      ["https://dispatch.example.test/", "https://dispatch.example.test"],
      ["http://dispatch.example.test:8080", "http://dispatch.example.test:8080"],
      ["https://10.0.0.7:8443", "https://10.0.0.7:8443"],
      ["https://xn--bcher-kva.example", "https://xn--bcher-kva.example"],
    ] as const) {
      expect(audienceEnvironment(given)).toEqual({
        DISPATCH_RESULTS_OIDC_AUDIENCE: origin,
        DISPATCH_SERVED_ORIGINS: origin,
      });
      expect(proofAudience(given, SERVER_URL)).toBe(origin);
    }
  });

  test("an explicit audience that is no origin as Dispatch writes one names the audience alone", () => {
    for (const given of [
      AUDIENCE,
      "dispatch-actions-result-proof",
      "https://dispatch.example.test/results",
      "https://dispatch.example.test//",
      "https://dispatch.example.test?audience=x",
      "https://dispatch.example.test#results",
      "https://probe@dispatch.example.test",
      "https://Dispatch.example.test",
      "HTTPS://dispatch.example.test",
      "https://dispatch.example.test:443",
      "http://dispatch.example.test:80",
      "http://dispatch.example.test:0",
      "https://dispatch_results.example.test",
      "https://ab--cd.example.test",
      "http://[::1]:8080",
      "ws://dispatch.example.test",
      "dispatch.example.test",
    ]) {
      expect(audienceEnvironment(given)).toEqual({ DISPATCH_RESULTS_OIDC_AUDIENCE: given });
      expect(proofAudience(given, SERVER_URL)).toBe(given);
    }
  });

  test("with LEGION_PROOF_DEADLINE_MS set, the candidate's start takes that deadline alone", () => {
    const env: Record<string, string | undefined> = { LEGION_PROOF_DEADLINE_MS: "1800000000000" };
    const lines: string[] = [];
    expect(candidateDeadline(env, (line) => lines.push(line))).toEqual({});
    expect(env).toEqual({ LEGION_PROOF_DEADLINE_MS: "1800000000000" });
    expect(lines).toEqual([]);
  });

  test("without it, the candidate's start keeps 120 s from its spawn and says so once", async () => {
    const env: Record<string, string | undefined> = {};
    const lines: string[] = [];
    const start = candidateDeadline(env, (line) => lines.push(line));
    // The stack reads a deadline before it builds the candidate, so one is named at once.
    expect(Number(env.LEGION_PROOF_DEADLINE_MS)).toBeGreaterThan(Date.now());
    expect(lines).toEqual([]);
    const before = Date.now();
    await start.portChosen?.("dispatch", 43210);
    const after = Date.now();
    const deadline = Number(env.LEGION_PROOF_DEADLINE_MS);
    expect(CANDIDATE_START_BOUND_MS).toBe(120_000);
    expect(deadline).toBeGreaterThanOrEqual(before + CANDIDATE_START_BOUND_MS);
    expect(deadline).toBeLessThanOrEqual(after + CANDIDATE_START_BOUND_MS);
    expect(lines).toEqual([
      `actions-result-proof: LEGION_PROOF_DEADLINE_MS is not set, so the candidate's start waits 120000 ms from its spawn, until ${new Date(deadline).toISOString()}; set it to the step's start plus its timeout-minutes, less 30 s, in epoch milliseconds`,
    ]);
  });

  test("the candidate's start failure names the stage, and a part and its reason, never child text", () => {
    const secret = fixtureSecret("childlog");
    const lines: string[] = [];
    const report = (failure: unknown) =>
      reportCandidateStartFailure("Dispatch stack", failure, (line) => lines.push(line));
    report(new PartNotReady("Dispatch", { kind: "guard" }, `booting ${secret}`));
    report(new PartNotReady("Dispatch", { kind: "exited", status: 3 }, `panic ${secret}`));
    report(new PartNotReady("Dispatch", { kind: "stopped" }, ""));
    report(new Error(`go build ./cmd/dispatch exited 1: undefined: ${secret}`));
    expect(lines).toEqual([
      "actions-result-proof: candidate startup: Dispatch was not ready by the guard in force",
      "actions-result-proof: candidate startup: Dispatch exited (3)",
      "actions-result-proof: candidate startup: Dispatch was not ready: its wait was stopped",
      "actions-result-proof: candidate startup: the Dispatch stack did not start",
    ]);
  });

  test("a pending operation rejects with stopped once its signal aborts", async () => {
    const stopped = new AbortController();
    const never = Promise.withResolvers<void>();
    const operation = untilStopped(stopped.signal, () => never.promise);
    stopped.abort();
    await expect(settled("the stopped operation", operation)).rejects.toThrow("stopped");
  });

  test("the forged token keeps the genuine run claims and key id with a 256-byte signature", () => {
    const token = forgeActionsToken(baseClaims, "published-key-id");
    const [header, payload, signature] = token.split(".");
    expect(JSON.parse(Buffer.from(header ?? "", "base64url").toString("utf8"))).toEqual({
      alg: "RS256",
      typ: "JWT",
      kid: "published-key-id",
    });
    expect(JSON.parse(Buffer.from(payload ?? "", "base64url").toString("utf8"))).toEqual(
      baseClaims
    );
    expect(Buffer.from(signature ?? "", "base64url").length).toBe(256);
  });

  test("the existing client must preserve the failing subject and every reporting-run identity field", () => {
    const row = {
      id: "fixture-row",
      attestation: {
        subject: [{ digest: { gitCommit: A } }],
        predicate: {
          project: "PROBE",
          check: options.check,
          verdict: "fail",
          observed:
            "Intentionally failing result-proof fixture. This is a transport probe, not model proof.",
          job: "reconcile",
          leg: "",
          run: {
            repository: REPOSITORY,
            workflow_ref: baseClaims.job_workflow_ref,
            ref: baseClaims.ref,
            event_name: baseClaims.event_name,
            run_id: baseClaims.run_id,
            attempt: Number(baseClaims.run_attempt),
            check_run_id: baseClaims.check_run_id,
            runner_environment: baseClaims.runner_environment,
          },
        },
      },
    };
    expect(() => requireStoredProbe(options, baseClaims, row.id, row)).not.toThrow();
    for (const [field, wrong] of [
      ["run_id", "999"],
      ["attempt", 3],
      ["check_run_id", "999"],
      ["workflow_ref", "example-org/probe/.github/workflows/wrong.yaml@refs/heads/main"],
    ] as const) {
      const changed = structuredClone(row);
      Object.assign(changed.attestation.predicate.run, { [field]: wrong });
      expect(() => requireStoredProbe(options, baseClaims, row.id, changed)).toThrow(
        "reporting identity"
      );
    }
    const wrongSubject = structuredClone(row);
    wrongSubject.attestation.subject = [{ digest: { gitCommit: B } }];
    expect(() => requireStoredProbe(options, baseClaims, row.id, wrongSubject)).toThrow(
      "checked commit"
    );
    const passing = structuredClone(row);
    passing.attestation.predicate.verdict = "pass";
    expect(() => requireStoredProbe(options, baseClaims, row.id, passing)).toThrow("verdict");
  });

  test("configuration requires full pins, a real negative-ref pin and an explicit local forgery", () => {
    expect(proofOptions(["--help"])).toBeUndefined();
    expect(proofOptions([...ARGUMENTS, "--probe-context", "standalone"])).toMatchObject({
      context: "standalone",
      sandboxCommit: B,
      checkedAncestor: A,
      localForged: false,
    });
    expect(() => proofOptions([...ARGUMENTS, "--probe-context", "skipped"])).toThrow(
      "seven probes"
    );
    expect(() =>
      proofOptions([...ARGUMENTS, "--probe-context", "standalone", "--local-forged"])
    ).toThrow("only for forged-token");
    expect(() => proofOptions([...ARGUMENTS, "--probe-context", "nonancestor"])).toThrow(
      "negative-ref"
    );
    expect(() =>
      proofOptions([
        ...ARGUMENTS,
        "--probe-context",
        "offdefault",
        "--negative-ref",
        "refs/heads/main",
        "--negative-commit",
        C,
      ])
    ).toThrow("different real branch");
    expect(
      proofOptions([
        ...ARGUMENTS,
        "--probe-context",
        "nonancestor",
        "--negative-ref",
        "refs/heads/proof/negative",
        "--negative-commit",
        C,
      ])
    ).toMatchObject({ negativeCommit: C });
    const shortPin = [...ARGUMENTS];
    shortPin[shortPin.indexOf(options.candidateCommit)] = "1234567";
    expect(() => proofOptions([...shortPin, "--probe-context", "standalone"])).toThrow(
      "40 lowercase hex digits"
    );
    const sameCommit = [...ARGUMENTS];
    sameCommit[sameCommit.indexOf(A)] = B;
    expect(() => proofOptions([...sameCommit, "--probe-context", "standalone"])).toThrow(
      "strictly older"
    );
  });
});
