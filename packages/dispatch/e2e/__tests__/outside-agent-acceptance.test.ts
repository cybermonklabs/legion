/** The blocks run the tailnet leg against stand-ins of what it drives, reading the rows it judges
 *  by its own controls PASS where those controls answer and not PASS where they do not.
 */

import { describe, expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { memoryRoot, temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { bounds, rowLimit } from "./bounded-subprocess";
import { blankFreeScratch, rowsOf, verdictsOf } from "./outside-agent-fixture";
import {
  fullLogin,
  holderSelf,
  inviteUrl,
  legBound,
  linkToken,
  liveStandInDispatches,
  type PreparedStandIn,
  passingControls,
  prepareStandIn,
  proxyRepository,
  runPreparedLeg,
  type StandInRun,
  type StandIns,
  serviceEnrollment,
  serviceGrant,
  unlistedPerson,
  workflowInputs,
  workflowRepository,
} from "./outside-agent-tailnet-stand-ins";

// Prefer tmpfs where it has room. Then this file's directories and its legs' own work do not wait
// on a shared disk. Up to eight concurrent runs may share the host. Each run holds this scratch once.
// The 32 MiB need is a free-space threshold for selecting tmpfs, not a reservation.
const scratchRoot = memoryRoot({ need: 32 * 2 ** 20 });
const scratch = temporaryDirectories("outside-agent-acceptance", { root: scratchRoot });
// The legs split each OUTSIDE_*_COMMAND on blanks, by design, so every script such a command names
// sits where the path holds no whitespace, even under a TMPDIR that holds some.
const blankFree = blankFreeScratch(scratch, scratchRoot, "outside-agent-acceptance-blank-free");

/** Prepares each run one at a time, then runs at most two legs at once (`runPreparedLeg`, each
 *  stopping its stand-in Dispatch when it ends). Every result keeps the input order, and a
 *  preparation that throws stops every stand-in Dispatch already prepared. */
async function runStandIns(...standIns: StandIns[]): Promise<StandInRun[]> {
  const prepared: PreparedStandIn[] = [];
  try {
    for (const each of standIns) prepared.push(await prepareStandIn(scratch, blankFree, each));
    const runs: StandInRun[] = [];
    for (let index = 0; index < prepared.length; index += 2) {
      const pair = prepared.slice(index, index + 2);
      runs.push(
        ...(await Promise.all(
          pair.map((each) => runPreparedLeg(each, scratch("cwd"), import.meta.url))
        ))
      );
    }
    return runs;
  } finally {
    for (const each of prepared) each.dispatch.stop();
  }
}

/** The slowest leg run of the measurement the `tailnetLeg` bound was read from, in milliseconds;
 *  the header of `bounded-subprocess.ts` holds how it was measured. The module's rule is that a
 *  bound is at least three times the largest reading of its kind, and the row below holds
 *  `tailnetLeg` to it. */
const largestLegRun = 115_715;

// A leg run is a bounded child under the leg's own bound, never under `short`, which is the bound
// of one command that starts nothing: a leg starts a few hundred processes one after another, so
// under load it passed that bound in CI while it was still printing its rows. This row reads this
// file and the stand-ins module as text, so a later change that files a leg run as a `short`
// child, or starts one outside `runPreparedLeg`, fails here rather than in CI at a bound. It runs
// wherever the file is collected: it starts nothing itself.
test("every leg run is a bounded child under the leg's own bound, which is no `short` one", () => {
  const read = (file: string): string =>
    readFileSync(fileURLToPath(new URL(file, import.meta.url)), "utf8");
  // The stand-ins module starts every leg, and names one bound for all of them.
  const standIns = read("./outside-agent-tailnet-stand-ins.ts");
  expect(
    [...standIns.matchAll(/\bbound:\s*([^,\n]+)/g)].map(([, name]) => name),
    "the stand-ins module names a bound other than legBound for a leg run"
  ).toEqual(["legBound"]);
  // This file starts no bounded child of its own: it takes the two names below from the module
  // and nothing else, so every leg run goes through `runPreparedLeg`.
  const here = read("./outside-agent-acceptance.test.ts");
  expect(
    here.match(/import \{([^}]*)\} from "\.\/bounded-subprocess";/)?.[1]?.trim(),
    "this file takes more than the bounds and the row limit from the bounded-child module"
  ).toBe("bounds, rowLimit");
  // And it names no bound as a word of its own: each row states its limit from `legBound`, so a
  // row's limit and its children's bound cannot name two kinds.
  for (const name of Object.keys(bounds)) {
    expect(here.includes(`"${name}"`), `this file names the ${name} bound as a word`).toBe(false);
  }
  // The bound keeps the module's rule against the reading it was read from.
  expect(bounds[legBound]).toBeGreaterThanOrEqual(3 * largestLegRun);
});

describe.skipIf(skipWithout("bash", "curl", "git", "base64", "bun"))(
  "the tailnet leg's own controls, against stand-ins",
  () => {
    test(
      "the workflow gets only the inputs its file declares, on stdin, the sweep's project among them, only in a private or internal repository, and a refused dispatch holds the gate at once",
      async () => {
        const [started, refused, inPublic, unread, internal, failedView] = await runStandIns(
          { ...passingControls, workflow: {} },
          { ...passingControls, workflow: { inputs: "edge_host=dispatch.edge.example" } },
          { ...passingControls, workflow: { visibility: "PUBLIC" } },
          { ...passingControls, workflow: { visibility: "" } },
          { ...passingControls, workflow: { visibility: "INTERNAL" } },
          { ...passingControls, workflow: { visibility: "INTERNAL", viewExit: 1 } }
        );
        if (
          started === undefined ||
          refused === undefined ||
          inPublic === undefined ||
          unread === undefined ||
          internal === undefined ||
          failedView === undefined
        ) {
          throw new Error("six runs, want six");
        }
        // An INTERNAL repository, which only the owning enterprise's members read, gets its run.
        expect({ verdicts: verdictsOf(internal.stdout), stdout: internal.stdout }).toMatchObject({
          verdicts: { T1: "PASS", public: "PASS" },
        });
        expect(existsSync(join(internal.state, "workflow-args"))).toBe(true);
        // A repository read as neither PRIVATE nor INTERNAL gets no run, nor one whose `gh repo
        // view` printed INTERNAL and exited 1: that view read nothing. The controls are the first
        // run, in a PRIVATE one, and the one above.
        for (const [run, said] of [
          [inPublic, "is PUBLIC, not PRIVATE or INTERNAL"],
          [unread, "could not be read"],
          [failedView, "gh repo view exited 1"],
        ] as const) {
          expect({ verdicts: verdictsOf(run.stdout), stdout: run.stdout }).toMatchObject({
            verdicts: { T1: "UNKNOWN", public: "UNKNOWN" },
          });
          expect(rowsOf(run.stdout).get("public")?.got).toContain(said);
          expect(existsSync(join(run.state, "workflow-args"))).toBe(false);
        }
        // The words name no input: those reach `gh` on its stdin alone.
        expect(
          readFileSync(join(started.state, "workflow-args"), "utf8").trim().split("\n")
        ).toEqual(["workflow", "run", "outside-edge-e2e.yaml", "-R", workflowRepository, "--json"]);
        const inputs = JSON.parse(
          readFileSync(join(started.state, "workflow-inputs.json"), "utf8")
        ) as Record<string, string>;
        expect(Object.keys(inputs).filter((name) => !workflowInputs.includes(name))).toEqual([]);
        expect(inputs).toMatchObject({
          checks: "all",
          project: "EXAMPLE",
          tailnet_user_code: "TEST-0001",
          sweep_project: "PRIV",
          invite_url: inviteUrl,
        });
        expect(Buffer.from(inputs.sweep_fills ?? "", "base64").toString()).toContain(
          `proxy_repo\t${proxyRepository}`
        );
        // The run's artifacts read as the local command's files are.
        expect({ verdicts: verdictsOf(started.stdout), stdout: started.stdout }).toMatchObject({
          verdicts: { T1: "PASS", T4: "PASS", public: "PASS", sweep: "PASS" },
        });
        // The full member's agent token and helper login are revoked on the normal path.
        expect(started.seen).toEqual(
          expect.arrayContaining([
            "DELETE /api/v1/me/agent-tokens/token-1",
            "POST /api/v1/machine-logins/cred-full-0001/revoke",
          ])
        );
        // An input the workflow does not declare: GitHub's 422, and no wait on the login only the
        // run would have approved.
        expect({ verdicts: verdictsOf(refused.stdout), stdout: refused.stdout }).toMatchObject({
          verdicts: { T1: "UNKNOWN", public: "UNKNOWN" },
        });
        expect(rowsOf(refused.stdout).get("public")?.got).toContain(
          'Unexpected inputs provided: ["edge_host"]'
        );
        expect(rowsOf(refused.stdout).get("T1")?.got).toContain("only the public leg approves");
      },
      rowLimit(
        { atOnce: [legBound, legBound] },
        { atOnce: [legBound, legBound] },
        { atOnce: [legBound, legBound] }
      )
    );

    test(
      "the full member's helper's login is revoked when a TERM ends the leg, and a failed preparation leaves no stand-in running",
      async () => {
        // A TERM after the full member's helper was approved: the leg's cleanup revokes its login.
        const [ended] = await runStandIns({ ...passingControls, t3Kills: true });
        if (ended === undefined) throw new Error("one run, want one");
        expect({ code: ended.code, seen: ended.seen }).toMatchObject({
          code: 143,
          seen: expect.arrayContaining(["POST /api/v1/machine-logins/cred-full-0001/revoke"]),
        });
        // A preparation that throws after its stand-in Dispatch started stops it, and stops each
        // stand-in of the runs prepared before it.
        const before = liveStandInDispatches();
        await expect(
          runStandIns(passingControls, { ...passingControls, failAfterDispatch: true })
        ).rejects.toThrow("a step after the stand-in Dispatch started failed");
        expect(liveStandInDispatches()).toBe(before);
      },
      // The one run, a bounded child under the leg's bound; the failed preparation runs no leg.
      rowLimit(legBound)
    );
  }
);

/* The browser gate (OUTSIDE_GATE=browser): the browser leg alone, run while nothing of the agents'
 * path serves. Against the stand-ins' owner commands, `dispatch` and workflow run (whose step `The
 * delisting window` the stand-in `gh` reports), every row passes and the agents' path is never
 * asked; each plant then makes the one row it aims at, and only that row's kin, not PASS. */
const browserRows = [
  "pins",
  "issue",
  "unlisted",
  "T5",
  "refusals",
  "reach",
  "sign-in",
  "projects",
  "limits",
  "grants",
  "public",
  "sweep",
  "pins-end",
  "gate",
];

/** The browser gate's run against stand-ins with `browser`'s plants. */
function browserRun(browser: StandIns["browser"]): StandIns {
  return { ...passingControls, browser };
}

describe.skipIf(skipWithout("bash", "curl", "git", "base64", "bun"))(
  "the browser gate against stand-ins",
  () => {
    const probeOf = (run: StandInRun): unknown =>
      JSON.parse(readFileSync(join(run.state, "workflow-inputs.json"), "utf8")).grants_probe_id;
    const holderReadBefore = "before\tkey-dir:existing-service-pod\n";
    const holderReadsAround = `${holderReadBefore}after\tkey-dir:existing-service-pod\n`;

    test(
      "every row passes on the owner commands, the workflow's checks and its window step, with no edge listener pin, no agents' input and no owner's browser session; the same stand-ins under OUTSIDE_GATE=all read the edge listener's pin",
      async () => {
        const [run] = await runStandIns(browserRun({}));
        if (run === undefined) throw new Error("one run, want one");
        const prepared = await prepareStandIn(scratch, blankFree, browserRun({}));
        const control = await runPreparedLeg(
          { ...prepared, env: { ...prepared.env, OUTSIDE_GATE: "all" } },
          scratch("cwd"),
          import.meta.url
        );
        const rows = rowsOf(run.stdout);
        // Every row PASS, in the gate's order, and the gate's exit 0.
        expect({ verdicts: verdictsOf(run.stdout), stdout: run.stdout }).toMatchObject({
          verdicts: Object.fromEntries(browserRows.map((name) => [name, "PASS"])),
        });
        expect([...rows.keys()]).toEqual(browserRows);
        expect(run.code).toBe(0);
        // The pins of the broker and Dispatch alone, though the pins file names an edge listener
        // whose file the deployment repository lacks.
        expect(rows.get("pins")?.got).not.toContain("edge-listener");
        expect(rows.get("unlisted")?.got).toContain("refused 409 PERSON_NOT_LISTED");
        expect(rows.get("T5")?.got).toContain("T5-cookie at at most");
        expect(rows.get("T5")?.got).toContain("T5-passkey at at most");
        // The workflow got the browser checks, Dispatch's routed control, the owner's one link
        // (not the link OUTSIDE_WORKFLOW_INPUTS held), the issue row's key and the probe grant,
        // the safe grant discovered only through its existing holder's self metadata, on stdin.
        const links = readFileSync(join(run.state, "links"), "utf8").trim().split("\n");
        expect(links).toHaveLength(1);
        const inputs = JSON.parse(
          readFileSync(join(run.state, "workflow-inputs.json"), "utf8")
        ) as Record<string, string>;
        expect(inputs).toEqual({
          checks: "browser",
          project: "EXAMPLE",
          routed_controls: "dispatch-healthz",
          invite_url: links[0],
          sweep_member_issue: "EXAMPLE-7",
          grants_probe_id: serviceGrant,
          sweep_project: "PRIV",
          sweep_fills: expect.any(String),
        });
        // The grants control came from the holder's two self reads, never a full member's list.
        expect(rows.get("grants")?.got).toContain(
          `the same service holder ${serviceEnrollment} held safe grant ${serviceGrant} before and after the run`
        );
        expect(run.seen).not.toContain("GET /api/v1/credential-grants");
        expect(readFileSync(join(run.state, "self-reads"), "utf8")).toBe(holderReadsAround);
        expect(readFileSync(join(run.state, "workflow-args"), "utf8")).not.toContain(linkToken);
        expect(`${run.stdout}${run.stderr}`).not.toContain(linkToken);
        // The window was read from the step's status; the owner's remove took the person off.
        expect(existsSync(join(run.state, "window-reads"))).toBe(true);
        expect(readFileSync(join(run.state, "listed"), "utf8")).not.toContain(
          "outside-e2e@example.com"
        );
        // Only the existing holder's identity and self reads; no helper, enrollment or secret read.
        expect(readFileSync(join(run.state, "agent-secrets-calls"), "utf8")).toBe(
          "identity --source\nself --json\nidentity --source\nself --json\n"
        );
        expect(run.seen).not.toContain("POST /api/v1/me/agent-tokens");
        expect(run.seen).not.toContain("GET /api/v1/projects/EXAMPLE/access");
        // The control: under OUTSIDE_GATE=all the edge listener's pin is read, and holds the gate.
        expect(rowsOf(control.stdout).get("pins")).toMatchObject({ verdict: "UNKNOWN" });
        expect(rowsOf(control.stdout).get("pins")?.got).toContain("edge-listener");
      },
      // Two preparations, then the control run and the browser run one after another, each a
      // bounded child under the leg's bound.
      rowLimit(legBound, legBound)
    );

    test(
      "the owner rows: a token refused 403 BROWSER_SESSION_REQUIRED starts no run, an address already listed gets a link and fails unlisted, a remove that removes nobody holds T5, and OUTSIDE_PUBLIC_COMMAND is refused",
      async () => {
        const [session, listed, kept, local] = await runStandIns(
          browserRun({ invite: "browser-session" }),
          browserRun({ unlistedListed: true }),
          browserRun({ removeNothing: true }),
          browserRun({ publicCommand: true })
        );
        if (
          session === undefined ||
          listed === undefined ||
          kept === undefined ||
          local === undefined
        ) {
          throw new Error("four runs, want four");
        }
        // Today's Dispatch answers an owner's token on the invite route 403
        // BROWSER_SESSION_REQUIRED: no link, so no run, and nothing reads PASS from it.
        expect({ verdicts: verdictsOf(session.stdout), stdout: session.stdout }).toMatchObject({
          verdicts: {
            unlisted: "UNKNOWN",
            T5: "UNKNOWN",
            refusals: "UNKNOWN",
            "sign-in": "UNKNOWN",
            public: "UNKNOWN",
            sweep: "UNKNOWN",
          },
        });
        expect(rowsOf(session.stdout).get("unlisted")?.got).toContain(
          "refused 403 BROWSER_SESSION_REQUIRED"
        );
        expect(rowsOf(session.stdout).get("public")?.got).toContain("no invitation link");
        expect(existsSync(join(session.state, "workflow-args"))).toBe(false);
        expect(session.code).toBe(2);
        // An address on the list gets its link: unlisted FAILs, and prints no link.
        expect({ verdicts: verdictsOf(listed.stdout), stdout: listed.stdout }).toMatchObject({
          verdicts: { unlisted: "FAIL", T5: "PASS", public: "PASS" },
        });
        expect(rowsOf(listed.stdout).get("unlisted")?.got).toContain(
          `made a link for ${unlistedPerson}`
        );
        expect(readFileSync(join(listed.state, "links"), "utf8").trim().split("\n")).toHaveLength(
          2
        );
        expect(`${listed.stdout}${listed.stderr}`).not.toContain(linkToken);
        expect(listed.code).toBe(1);
        // The run's own T5 rows pass, yet the list still names the person: no removal was made.
        expect({ verdicts: verdictsOf(kept.stdout), stdout: kept.stdout }).toMatchObject({
          verdicts: { T5: "UNKNOWN", unlisted: "PASS", public: "PASS" },
        });
        expect(rowsOf(kept.stdout).get("T5")?.got).toContain("the access list reads true");
        expect(kept.code).toBe(2);
        // A local public command cannot open the browser gate's window: no run starts.
        expect({ verdicts: verdictsOf(local.stdout), stdout: local.stdout }).toMatchObject({
          verdicts: { T5: "UNKNOWN", public: "UNKNOWN", refusals: "UNKNOWN" },
        });
        expect(rowsOf(local.stdout).get("public")?.got).toContain("OUTSIDE_PUBLIC_COMMAND");
        expect(existsSync(join(local.state, "workflow-args"))).toBe(false);
      },
      rowLimit({ atOnce: [legBound, legBound] }, { atOnce: [legBound, legBound] })
    );

    test.each([
      { rows: ["FAIL", "PASS"] as const, self: undefined, verdict: "FAIL" },
      { rows: ["PASS", "FAIL"] as const, self: undefined, verdict: "FAIL" },
      { rows: ["FAIL", "PASS"] as const, self: "absent" as const, verdict: "FAIL" },
      { rows: ["PASS", "FAIL"] as const, self: "absent" as const, verdict: "FAIL" },
      { rows: ["UNKNOWN", "PASS"] as const, self: undefined, verdict: "UNKNOWN" },
      { rows: ["PASS", "UNKNOWN"] as const, self: undefined, verdict: "UNKNOWN" },
      { rows: ["PASS", "unexpected"] as const, self: undefined, verdict: "UNKNOWN" },
      { rows: ["PASS", ""] as const, self: undefined, verdict: "UNKNOWN" },
      { rows: "none" as const, self: undefined, verdict: "UNKNOWN" },
    ])(
      "grants driver rows $rows with holder $self read $verdict",
      async ({ rows, self, verdict }) => {
        const [run] = await runStandIns(browserRun({ grantRows: rows, self }));
        if (run === undefined) throw new Error("one run, want one");
        expect({ verdicts: verdictsOf(run.stdout), stdout: run.stdout }).toMatchObject({
          verdicts: { grants: verdict, gate: verdict },
        });
        expect(run.code).toBe(verdict === "FAIL" ? 1 : 2);
        expect(probeOf(run)).toBe(self === "absent" ? undefined : serviceGrant);
        if (self === "absent") {
          expect(existsSync(join(run.state, "self-reads"))).toBe(false);
        } else {
          expect(readFileSync(join(run.state, "self-reads"), "utf8")).toBe(holderReadsAround);
        }
        if (rows === "none") {
          expect(rowsOf(run.stdout).get("grants")?.got).toContain(
            "the run left no outside-edge-grants.tsv"
          );
        }
      },
      rowLimit(legBound)
    );

    const unsafeHolderReads = [
      ["failed command", holderSelf(), 1],
      ["empty output", "", 0],
      ["whitespace output", " \n\t", 0],
      ["malformed JSON", `${holderSelf()} trailing`, 0],
      ["null response", "null", 0],
      ["null enrollment", holderSelf({ enrollment_id: null }), 0],
      ["missing enrollment", holderSelf({ enrollment_id: undefined }), 0],
      ["empty enrollment", holderSelf({ enrollment_id: "" }), 0],
      ["missing operator", holderSelf({ operator: undefined, nested: { operator: null } }), 0],
      ["named operator", holderSelf({ operator: fullLogin }), 0],
      ["missing kind", holderSelf({ kind: undefined }), 0],
      ["non-pod kind", holderSelf({ kind: "machine" }), 0],
      ["missing approver", holderSelf({}, { approver: undefined, nested: { approver: null } }), 0],
      ["named approver", holderSelf({}, { approver: fullLogin }), 0],
      ["anyone approver", holderSelf({}, { approver: "anyone" }), 0],
      ["missing grant id", holderSelf({}, { grant_id: undefined }), 0],
      ["empty grant id", holderSelf({}, { grant_id: "" }), 0],
      ["missing expiry", holderSelf({}, { expires_at: undefined }), 0],
      ["invalid expiry", holderSelf({}, { expires_at: "2099-02-30T00:00:00Z" }), 0],
      ["expired grant", holderSelf({}, { expires_at: "2000-01-01T00:00:00Z" }), 0],
      ["empty grants", holderSelf({ grants: [] }), 0],
      ["null grants", holderSelf({ grants: null }), 0],
      ["missing grants", holderSelf({ grants: undefined }), 0],
    ] as const;

    test.each(unsafeHolderReads.map(([fault, stdout, exit]) => ({ fault, stdout, exit })))(
      "grants reject $fault before and after the workflow",
      async ({ fault, stdout, exit }) => {
        const [before, after] = await runStandIns(
          browserRun({ self: { before: { stdout, exit } } }),
          browserRun({ self: { after: { stdout, exit } } })
        );
        if (before === undefined || after === undefined) throw new Error("two runs, want two");
        for (const [phase, run] of [
          ["before", before],
          ["after", after],
        ] as const) {
          const where = `${fault} ${phase} the workflow`;
          expect({ verdicts: verdictsOf(run.stdout), stdout: run.stdout }, where).toMatchObject({
            verdicts: { grants: "UNKNOWN", gate: "UNKNOWN" },
          });
          expect(run.code, where).toBe(2);
          expect(probeOf(run), where).toBe(phase === "before" ? undefined : serviceGrant);
          // A first read that fails retains no holder, so no second read is made after it.
          expect(readFileSync(join(run.state, "self-reads"), "utf8"), where).toBe(
            phase === "before" ? holderReadBefore : holderReadsAround
          );
          expect(run.seen, where).not.toContain("GET /api/v1/credential-grants");
          expect(`${run.stdout}${run.stderr}`, where).not.toContain("trailing");
          expect(`${run.stdout}${run.stderr}`, where).not.toContain(
            "holder adapter private diagnostic"
          );
        }
      },
      rowLimit({ atOnce: [legBound, legBound] })
    );

    test.each([
      {
        change: "enrollment changed",
        after: holderSelf({ enrollment_id: "another-holder" }),
        verdict: "UNKNOWN",
      },
      {
        change: "original grant missing",
        after: holderSelf({}, { grant_id: "another-grant" }),
        verdict: "UNKNOWN",
      },
      {
        change: "list reordered with a different eligible first grant",
        after: holderSelf({
          grants: [
            {
              grant_id: "another-grant",
              request_id: "another-request",
              approver: null,
              expires_at: null,
            },
            {
              grant_id: serviceGrant,
              request_id: "original-request",
              approver: null,
              expires_at: "2099-01-01T00:00:00Z",
            },
          ],
        }),
        verdict: "PASS",
      },
    ])(
      "grants retain holder and probe: $change",
      async ({ after, verdict }) => {
        const [run] = await runStandIns(browserRun({ self: { after: { stdout: after } } }));
        if (run === undefined) throw new Error("one run, want one");
        expect({ verdicts: verdictsOf(run.stdout), stdout: run.stdout }).toMatchObject({
          verdicts: { grants: verdict, gate: verdict },
        });
        expect(run.code).toBe(verdict === "PASS" ? 0 : 2);
        expect(probeOf(run)).toBe(serviceGrant);
        expect(readFileSync(join(run.state, "self-reads"), "utf8")).toBe(holderReadsAround);
      },
      rowLimit(legBound)
    );

    test(
      "the owner's acts by the owner's browser session, with the called origin's Origin: every row passes with no owner command; a write sent another Origin is refused 403 ORIGIN_REFUSED, which the rows name; and with neither, the rows read UNKNOWN naming both",
      async () => {
        const [byCookie, otherOrigin, neither] = await runStandIns(
          browserRun({ ownerByCookie: true }),
          {
            ...browserRun({ ownerByCookie: true }),
            legChange: (text) =>
              text.replace(
                '-H "Origin: $OUTSIDE_TAILNET_DISPATCH_URL"',
                '-H "Origin: https://elsewhere.example"'
              ),
          },
          { ...browserRun({ ownerByCookie: true }), cookie: "absent" }
        );
        if (byCookie === undefined || otherOrigin === undefined || neither === undefined) {
          throw new Error("three runs, want three");
        }
        expect({ verdicts: verdictsOf(byCookie.stdout), stdout: byCookie.stdout }).toMatchObject({
          verdicts: Object.fromEntries(browserRows.map((name) => [name, "PASS"])),
        });
        expect(byCookie.seen).toEqual(
          expect.arrayContaining([
            "PUT /api/v1/projects/EXAMPLE/access/people/outside-e2e@example.com",
            "GET /api/v1/projects/EXAMPLE/access",
            "POST /api/v1/projects/EXAMPLE/access/people/outside-e2e@example.com/invitations",
            "DELETE /api/v1/projects/EXAMPLE/access/people/outside-e2e@example.com",
          ])
        );
        expect(rowsOf(byCookie.stdout).get("unlisted")?.got).toContain(
          "refused 409 PERSON_NOT_LISTED"
        );
        expect(`${byCookie.stdout}${byCookie.stderr}`).not.toContain(linkToken);
        // The control: the same acts sent another Origin are refused, and no run starts.
        expect({
          verdicts: verdictsOf(otherOrigin.stdout),
          stdout: otherOrigin.stdout,
        }).toMatchObject({ verdicts: { unlisted: "UNKNOWN", public: "UNKNOWN", T5: "UNKNOWN" } });
        expect(rowsOf(otherOrigin.stdout).get("unlisted")?.got).toContain(
          "refused 403 ORIGIN_REFUSED"
        );
        expect(rowsOf(otherOrigin.stdout).get("public")?.got).toContain(
          "exited 1 (403 ORIGIN_REFUSED)"
        );
        expect(existsSync(join(otherOrigin.state, "workflow-args"))).toBe(false);
        // Neither a command nor the session: each owner row names both.
        expect(verdictsOf(neither.stdout)).toMatchObject({
          unlisted: "UNKNOWN",
          public: "UNKNOWN",
        });
        expect(rowsOf(neither.stdout).get("unlisted")?.got).toContain(
          "neither OUTSIDE_OWNER_INVITE_COMMAND nor the owner's browser session OUTSIDE_FULL_COOKIE_FILE is given"
        );
        expect(existsSync(join(neither.state, "workflow-args"))).toBe(false);
      },
      rowLimit({ atOnce: [legBound, legBound] }, legBound)
    );
  }
);
