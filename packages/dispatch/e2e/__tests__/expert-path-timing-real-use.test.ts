/** Job: no browser row reads real use, so these rows run the expert-path timing CLI over planted
 *  journals and hold what counts as real use: a Send acting for another actor, a broadcast, a
 *  session-authored Send and an issue-target Send never enter the delivery counts, and a RUM
 *  action without its signed-in login refuses the read. */

import { expect, test } from "bun:test";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { projectJournal, stamp } from "../../scripts/expert-path/expert-path-inputs";
import { checkRecord } from "../../scripts/expert-path/expert-path-record";
import { DATABASE_PART } from "../../scripts/expert-path/expert-path-schema";
import { origin, postRollFixture, twoDeployments } from "./expert-path-timing-deployment-fixtures";
import {
  cli,
  login,
  markEnvelope,
  readFlags,
  servers,
  timingRow,
  uuid,
  window,
} from "./expert-path-timing-fixtures";

const dirs = temporaryDirectories("expert-path-timing-real-use");
const stubDirs = temporaryDirectories("expert-path-timing-real-use-stubs", {
  root: bunModuleRoot(),
});

function send(n: number) {
  return {
    id: 2 * n,
    created_at: stamp(window.from + 1000 * n),
    type: "message.created",
    actor: { kind: "user", id: login },
    payload: { id: uuid(n), target: `session:session-${n}`, broadcast_id: null },
  };
}

test("acting for another actor, broadcast, session-authored and issue-target Sends never enter real-use delivery counts", async () => {
  const directory = dirs();
  const original = send(1);
  const acted = send(2);
  const broadcast = send(3);
  const session = send(4);
  const issue = send(5);
  const excluded = [
    { ...acted, actor: { ...acted.actor, act: { kind: "session", id: "session-actor" } } },
    { ...broadcast, payload: { ...broadcast.payload, broadcast_id: uuid(99) } },
    { ...session, actor: { kind: "session", id: "session-4" } },
    { ...issue, payload: { ...issue.payload, target: "issue:EXAMPLE-12" } },
  ];
  expect(projectJournal(original)).toMatchObject({ kind: "send", message: uuid(1), login });
  for (const event of excluded) expect(projectJournal(event)).toBeUndefined();
  const events = [original, ...excluded].flatMap((event, i) => {
    const n = i + 1;
    return [
      event,
      {
        id: 2 * n + 1,
        created_at: stamp(window.from + 1000 * n + 25),
        type: "message.accepted",
        actor: { kind: "session", id: `session-${n}` },
        payload: {
          message_id: uuid(n),
          session_id: `session-${n}`,
          target: `session:session-${n}`,
          attempt: 1,
          accepted_as: "user_turn",
        },
      },
    ];
  });
  events.sort((a, b) => b.id - a.id);
  const logFile = join(directory, "requests.json");
  const preload = join(stubDirs(), "journal.js");
  await Promise.all([
    Bun.write(logFile, "[]"),
    Bun.write(
      preload,
      `Bun.spawn = () => { throw new Error("Unexpected external command"); };
globalThis.fetch = async (url, options) => {
  if (url.href !== "${origin}/api/v2/events?sort=-id&limit=1000" || options?.method !== "GET") {
    throw new Error("Unexpected fixture fetch");
  }
  return Response.json({ items: ${JSON.stringify(events)} });
};
`
    ),
  ]);
  const run = await cli(
    [...readFlags, "--log-file", logFile, "--dispatch-url", origin],
    { DISPATCH_TOKEN: "fixture-journal" },
    preload
  );
  expect(run.status).toBe(0);
  expect(run.stderr).toBe("");
  for (const cohort of ["Configured login", "All people"]) {
    expect(timingRow(run.stdout, "Message delivery", DATABASE_PART, cohort)).toContain(
      "| 1 | — | — | — |"
    );
  }
  checkRecord(run.stdout);
});

test("a matching RUM action without its signed-in login refuses the CLI read", async () => {
  const directory = dirs();
  const { flags, env, preload } = await postRollFixture(directory, stubDirs(), servers, []);
  const deployments = join(directory, "deployments.json");
  const action = markEnvelope(
    "signed-in",
    window.from + 1000,
    "dispatch.first-screen",
    "/",
    login,
    {
      duration_ms: 10,
      render_source: "element",
    }
  );
  await Promise.all([
    Bun.write(deployments, JSON.stringify(twoDeployments)),
    Bun.write(
      preload,
      `globalThis.fetch = async (url, options) => {
  if (url.href === "https://api.datadoghq.com/api/v2/rum/events/search" && options?.method === "POST") {
    const action = ${JSON.stringify(action)};
    if (process.env.FIXTURE_MISSING_LOGIN) delete action.attributes.attributes.usr;
    return Response.json({ data: [action], meta: { status: "done" } });
  }
  if (url.href === "${origin}/api/v2/events?sort=-id&limit=1000" && options?.method === "GET") {
    return Response.json({ items: [] });
  }
  throw new Error("Unexpected fixture fetch");
};
`
    ),
  ]);
  const args = [...flags, "--deployments", deployments];
  const signedIn = await cli(args, env, preload);
  expect(signedIn.status).toBe(0);
  expect(signedIn.stderr).toBe("");
  expect(
    timingRow(signedIn.stdout, "Inbox first screen", "Whole step", "Configured login")
  ).toContain("| 1 | — | — | — |");
  checkRecord(signedIn.stdout);
  expect(await cli(args, { ...env, FIXTURE_MISSING_LOGIN: "1" }, preload)).toEqual({
    status: 2,
    stdout: "",
    stderr: "A matching Dispatch RUM action lacks its ID, UTC time or signed-in login.\n",
  });
});
