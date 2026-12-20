import { describe, expect, test } from "bun:test";
import { workflowHarness } from "./workflow-harness";

// require_proof_human (lib/workflow.sh) under workflow-harness.ts, against a fake gh: it prints
// FAKE_GH_LOGIN for the viewer query, writes FAKE_GH_STDERR to stderr, exits FAKE_GH_EXIT, and logs
// each call with the GH_REPO it was given.
const harness = workflowHarness(
  "proof-human-test",
  `#!/usr/bin/env bash
printf 'GH_REPO=%s %s\\n' "\${GH_REPO:-}" "$*" >>"$FAKE_GH_LOG"
[ -z "\${FAKE_GH_STDERR:-}" ] || printf '%s\\n' "$FAKE_GH_STDERR" >&2
case "$*" in *viewer*) printf '%s\\n' "$FAKE_GH_LOGIN" ;; esac
exit "\${FAKE_GH_EXIT:-0}"
`
);

// The driver runs require_proof_human in its prerequisites check, which its refusal names.
function run(script: string, fake: { login?: string; stderr?: string; exit?: number } = {}) {
  return harness(`check=prerequisites\n${script}`, {
    FAKE_GH_LOGIN: fake.login ?? "",
    FAKE_GH_STDERR: fake.stderr ?? "",
    FAKE_GH_EXIT: String(fake.exit ?? 0),
  });
}

// The refusal names the account it found right before the smoke repository; the proof human's own
// name and the repository appear on every refusal, so only that position tells the two apart.
const refusedAs = (login: string) =>
  new RegExp(
    `^FAIL prerequisites: .* ${login.replace(/[[\]]/g, "\\$&")} for sjawhar/legion-smoke\\b`
  );

describe("require_proof_human", () => {
  test("passes the sjawhar-agent App's bot, asking gh with GH_REPO naming the smoke repository", () => {
    const r = run("require_proof_human", { login: "sjawhar-agent[bot]" });
    expect(r.status).toBe(0);
    expect(r.calls).toHaveLength(1);
    expect(r.calls[0]).toStartWith("GH_REPO=sjawhar/legion-smoke api graphql ");
  });

  // A Legion pane's gh acts as its role's App, whatever GitHub names that App: the logins below are
  // stand-ins for the two, and are refused as any account but the proof human is.
  test("refuses every other account in one line naming it", () => {
    for (const login of [
      "sjawhar",
      "sjawhar-agent",
      "example-review[bot]",
      "example-implement[bot]",
    ]) {
      const r = run("require_proof_human\necho unreachable", { login });
      expect(r.status).toBe(1);
      expect(r.stdout).not.toContain("unreachable");
      expect(r.stderr.trimEnd().split("\n")).toHaveLength(1);
      expect(r.stderr).toMatch(refusedAs(login));
    }
  });

  test("refuses an empty answer as no account", () => {
    const r = run("require_proof_human", { login: "" });
    expect(r.status).toBe(1);
    expect(r.stderr).toMatch(refusedAs("no account"));
  });

  // An agent session that inherited a personal GH_TOKEN still reaches the user's account; the
  // devbox shim says so on stderr, which is the operator's only clue.
  test("a refusal carries what gh said on stderr, joined into its one line", () => {
    const said =
      "gh shim: GH_TOKEN inherited from the environment (ghp_…, a PERSONAL token); not routing";
    const r = run("require_proof_human", { login: "sjawhar", stderr: `${said}\nsecond line` });
    expect(r.status).toBe(1);
    expect(r.stderr.trimEnd().split("\n")).toHaveLength(1);
    expect(r.stderr).toMatch(refusedAs("sjawhar"));
    expect(r.stderr).toContain(`${said} second line`);
  });

  test("refuses a gh that cannot answer, with its reason", () => {
    const reason = "gh: To use GitHub CLI in automation, set the GH_TOKEN environment variable.";
    const r = run("require_proof_human", { stderr: reason, exit: 4 });
    expect(r.status).toBe(1);
    expect(r.stderr.trimEnd().split("\n")).toHaveLength(1);
    expect(r.stderr).toContain(reason);
  });

  // Three ways reach a wrong account, and gh can fail outright: a plain shell (the user's login),
  // a Legion pane (its own App), an agent session with a personal GH_TOKEN (the token's owner). The
  // gh-failure reason is one no requirement word appears in, so the words below are the refusal's.
  test("every refusal states the requirement for both routes, whatever reached the wrong account", () => {
    const causes = [
      { login: "sjawhar" },
      { login: "example-implement[bot]" },
      { login: "sjawhar", stderr: "gh shim: inherited from the environment (a PERSONAL token)" },
      { stderr: "gh: Bad credentials (HTTP 401)", exit: 4 },
    ];
    for (const fake of causes) {
      const r = run("require_proof_human", fake);
      expect(r.status).toBe(1);
      expect(r.stderr).toMatch(/own Oh My Pi session/);
      expect(r.stderr).toMatch(/not a Legion pane/);
      expect(r.stderr).toMatch(/Legion issue pod with LEGION_E2E_PROOF_HUMAN_SECRET/);
      expect(r.stderr).toMatch(/no personal GH_TOKEN/);
    }
  });
});
