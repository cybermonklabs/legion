#!/usr/bin/env bun
/**
 * Tester's real-extension switch probes for INFRA-9352 (#13157's goal, guarding #12522): the real
 * pi-envoy extension, Bun's real fetch and timers, real NATS (ENVOY_NATS_URL), and a stand-in
 * listener on PROBE_PORT that records every registration with the host visit it arrived in.
 * MODE:
 *   own      A subscribes TA; A -> B (REASON); B subscribes TB; B -> A (resume).
 *   toolaba  A's registration of FIRST is held; envoy_subscribe(TOPIC) queues behind it; A -> B
 *            (REASON) and, once B is accepted, back to A; then the held registration is released.
 *            SWITCH=0: no switch (control).
 *   tool403  As toolaba, and the listener refuses TOPIC for the session's projects (403).
 *   replay   A's tool subscribes T; its registration is answered FAIL (503 or none = 200);
 *            A -> B (REASON) -> A (resume).
 *   wire     A's tool subscribes T; that registration is held on the wire; A -> B (REASON); it is
 *            answered 200 while the host is on B; then B -> A (resume).
 *   rolefork A subscribes TA and claims ROLE (configured topic RT, ENVOY_ROLE_TOPICS); the host
 *            forks A -> B with no reason, so B continues the hold.
 *   unheld   A's file records a claim of ROLE, the role has no live holder and a claim is refused
 *            409 (held by A), so A opens RT without a hold; A -> B (new); B -> A (resume).
 * Prints one `tester-real-report <json>` line. Run from packages/pi-envoy/test:
 *   bun --preload ../scripts/role-takeover/host-stub.ts tester-real-switch.ts
 */
import type { PiApi } from "@legion/pi-shared/pi-types";
import envoyExtension from "../extensions/envoy";
import { projectRefusal } from "@legion/envoy-client/test/subscribe-answer";
import { createStandInHost, processSessionContext, standInListenerFetch } from "./stand-in-host";

const PORT = Number(process.env.PROBE_PORT);
const MODE = process.env.MODE ?? "own";
const REASON = (process.env.REASON ?? "resume") as "resume" | "new";
const SWITCH = process.env.SWITCH !== "0";
const FAIL = process.env.FAIL ?? "503";
const A = `ses_tester_real_${PORT}_a`;
const B = `ses_tester_real_${PORT}_b`;
const TA = "notifications.team.tester-own-a";
const TB = "notifications.team.tester-own-b";
const FIRST = "notifications.team.tester-first";
const TOPIC = "notifications.team.tester-tool";
const T = "notifications.team.tester-replay";
const ROLE = "legion-controller";
const RT = "notifications.team.tester-role-t";

Math.random = () => 0;
const t0 = performance.now();
const at = () => Math.round(performance.now() - t0);

let current = A;
let visit = "A1";
type Registration = { at: number; visit: string; session: string; topics: string[]; status: number };
const registrations: Registration[] = [];
const requests: string[] = [];
const answer = standInListenerFetch();
let holdTopic: string | undefined;
let heldStatus = 200;
const held = Promise.withResolvers<void>();
const release = Promise.withResolvers<void>();
let refuseTopic: string | undefined;
let failTopic: string | undefined;

Bun.serve({
  hostname: "127.0.0.1",
  port: PORT,
  fetch: async (request) => {
    const text = await request.text();
    const url = new URL(request.url);
    const body = text === "" ? {} : JSON.parse(text);
    if (url.pathname !== "/v1/interests/subscribe") requests.push(`${visit} ${request.method} ${url.pathname}${url.pathname === "/v1/interests/unsubscribe" ? ` ${String(body.session_id)} ${JSON.stringify(body.topics)}` : ""}`);
    if (MODE === "unheld" && url.pathname === `/v1/roles/${ROLE}` && request.method === "GET") {
      return Response.json({ error: "no live holder" }, { status: 404 });
    }
    if (MODE === "unheld" && url.pathname === "/v1/roles/set") {
      return Response.json({ error: `role ${ROLE} is held by ${A}`, role: ROLE, holder: A }, { status: 409 });
    }
    if (url.pathname === "/v1/roles/set") {
      return Response.json({ session_id: body.session_id, machine_id: "test", dir: "/tmp", topics: [`notifications.role.${body.role}`] });
    }
    if (url.pathname === `/v1/roles/${ROLE}` && request.method === "GET") {
      return Response.json({ role: ROLE, holder: A, last_seen: 1 });
    }
    if (url.pathname === "/v1/interests/subscribe") {
      const topics: string[] = Array.isArray(body.topics) ? body.topics : [];
      const entry: Registration = { at: at(), visit, session: String(body.session_id), topics, status: 0 };
      registrations.push(entry);
      if (holdTopic !== undefined && topics.includes(holdTopic)) {
        holdTopic = undefined;
        held.resolve();
        await release.promise;
        entry.status = heldStatus;
        if (heldStatus !== 200) return Response.json({ error: "listener overloaded" }, { status: heldStatus });
      } else if (refuseTopic !== undefined && topics.includes(refuseTopic)) {
        entry.status = 403;
        return Response.json(projectRefusal([refuseTopic], "topic_not_in_project"), { status: 403 });
      } else if (failTopic !== undefined && topics.includes(failTopic)) {
        entry.status = 503;
        return Response.json({ error: "listener overloaded" }, { status: 503 });
      } else {
        entry.status = 200;
      }
    }
    return answer(request.url, { method: request.method, body: text === "" ? undefined : text });
  },
});

const transcripts: Record<string, { type: "custom"; customType: string; data: unknown }[]> = {
  [A]: MODE === "unheld" ? [{ type: "custom", customType: "envoy-role-claim", data: { role: ROLE } }] : [],
  [B]: [],
};
const notices: string[] = [];
const host = createStandInHost();
const pi = {
  ...host.pi,
  appendEntry: (customType: string, data: unknown) => {
    transcripts[current]?.push({ type: "custom", customType, data });
  },
};
const base = processSessionContext({ sessionID: A, cwd: process.cwd(), entries: [], notify: (m) => void notices.push(`${at()} ${visit} ${m}`) });
const context = {
  ...base,
  sessionManager: {
    ...base.sessionManager,
    getSessionId: () => current,
    getBranch: () => transcripts[current] ?? [],
    getEntries: () => transcripts[current] ?? [],
  },
  setInterval: (run: () => void, everyMs: number) => setInterval(run, everyMs),
  setTimeout: (run: () => void, delayMs: number) => setTimeout(run, delayMs),
};
const tool = (name: string) => {
  const found = host.tools.find((each) => each.name === name);
  if (found === undefined) throw new Error(`no ${name} tool`);
  return found;
};
const accepted = (session: string, after: number) =>
  registrations.some((r) => r.session === session && r.at >= after && r.status === 200);
const until = async (what: string, ready: () => boolean, ms = 15_000) => {
  const end = at() + ms;
  while (!ready()) {
    if (at() > end) throw new Error(`gave up waiting for ${what}`);
    await Bun.sleep(20);
  }
};
const waitFailures: string[] = [];
const switchTo = async (session: string, label: string, reason: "resume" | "new") => {
  current = session;
  visit = label;
  const from = at();
  await handlers.get("session_switch")?.({ reason }, context);
  await until(`an accepted registration of ${label}`, () => accepted(session, from)).catch((e: unknown) => {
    waitFailures.push(String(e));
  });
  await Bun.sleep(300);
};
const handlers = host.handlers;

await envoyExtension(pi as unknown as PiApi);
await handlers.get("session_start")?.({}, context);
await until("A's first registration", () => accepted(A, 0));
await Bun.sleep(500);

const out: Record<string, unknown> = { mode: MODE, reason: REASON, switch: SWITCH };
const of = (label: string, topic: string) =>
  registrations.filter((r) => r.visit === label).map((r) => `${r.status}:${r.topics.includes(topic)}`);

if (MODE === "own") {
  out.subscribeA = (await tool("envoy_subscribe").execute("", { topics: [TA] })).details;
  const toB = at();
  await switchTo(B, "B", REASON);
  const bFirst = registrations.find((r) => r.session === B && r.at >= toB);
  out.bFirstTopics = bFirst?.topics;
  out.bFirstCarriesA = bFirst !== undefined && bFirst.topics.some((t) => t === TA || t === `notifications.agent.${A}`);
  out.subscribeB = (await tool("envoy_subscribe").execute("", { topics: [TB] })).details;
  await Bun.sleep(300);
  const toA = at();
  await switchTo(A, "A2", "resume");
  await Bun.sleep(1500);
  const a2 = registrations.filter((r) => r.session === A && r.at >= toA);
  out.a2Topics = a2.map((r) => r.topics);
  out.a2CarriesTA = a2.length > 0 && a2.every((r) => r.topics.includes(TA));
  out.a2CarriesB = a2.some((r) => r.topics.some((t) => t === TB || t === `notifications.agent.${B}`));
} else if (MODE === "toolaba" || MODE === "tool403") {
  if (MODE === "tool403") refuseTopic = TOPIC;
  holdTopic = FIRST;
  const first = tool("envoy_subscribe").execute("", { topics: [FIRST] }).catch((e) => `threw ${String(e)}`);
  await held.promise;
  const toolAt = at();
  let toolAnswer: unknown = "pending";
  let toolText = "";
  const subscribing = tool("envoy_subscribe")
    .execute("", { topics: [TOPIC] })
    .then((v: { details?: unknown; content?: { text?: string }[] }) => {
      toolAnswer = v.details ?? v;
      toolText = (v.content ?? []).map((c) => c.text ?? "").join(" ");
    }, (e: unknown) => (toolAnswer = `threw ${String(e)}`));
  await Bun.sleep(300);
  if (SWITCH) {
    await switchTo(B, "B", REASON);
    await switchTo(A, "A2", "resume");
  }
  release.resolve();
  await first;
  await subscribing;
  await Bun.sleep(2000);
  out.toolAt = toolAt;
  out.toolAnswer = toolAnswer;
  out.toolText = toolText;
  out.carriedTopic = registrations.filter((r) => r.topics.includes(TOPIC)).map((r) => `${r.visit}:${r.session === A ? "a" : "b"}@${r.at}/${r.status}`);
  const laterFrom = at();
  out.later = (await tool("envoy_subscribe").execute("", { topics: ["notifications.team.tester-later"] }).catch((e: unknown) => `threw ${String(e)}`)) as unknown;
  await Bun.sleep(500);
  out.laterCarriesTopic = registrations.filter((r) => r.at >= laterFrom && r.session === current).map((r) => `${r.status}:${r.topics.includes(TOPIC)}`);
} else if (MODE === "replay") {
  if (FAIL === "503") failTopic = T;
  out.tool = (await tool("envoy_subscribe").execute("", { topics: [T] })).details;
  await Bun.sleep(500);
  failTopic = undefined;
  const toB = at();
  await switchTo(B, "B", REASON);
  out.bCarriesT = registrations.some((r) => r.session === B && r.at >= toB && r.topics.includes(T));
  const toA = at();
  await switchTo(A, "A2", "resume");
  await Bun.sleep(1500);
  out.a2CarriesT = registrations.some((r) => r.session === A && r.at >= toA && r.topics.includes(T));
} else if (MODE === "wire") {
  holdTopic = T;
  const subscribing = tool("envoy_subscribe").execute("", { topics: [T] }).then((v: { details?: unknown }) => v.details ?? v, (e: unknown) => `threw ${String(e)}`);
  await held.promise;
  const toB = at();
  current = B;
  visit = "B";
  const switching = handlers.get("session_switch")?.({ reason: REASON }, context);
  await Bun.sleep(200);
  release.resolve();
  out.tool = await subscribing;
  await switching;
  await until("an accepted registration of B", () => accepted(B, toB));
  out.bCarriesT = registrations.some((r) => r.session === B && r.at >= toB && r.topics.includes(T));
  await Bun.sleep(300);
  const toA = at();
  await switchTo(A, "A2", "resume");
  await Bun.sleep(1500);
  out.a2CarriesT = registrations.some((r) => r.session === A && r.at >= toA && r.topics.includes(T));
}
if (MODE === "rolefork") {
  out.subscribeA = (await tool("envoy_subscribe").execute("", { topics: [TA] })).details;
  out.claim = (await tool("envoy_role_set").execute("", { role: ROLE })).details;
  await Bun.sleep(800);
  const toB = at();
  current = B;
  visit = "B";
  await handlers.get("session_switch")?.({ reason: undefined }, context);
  await until("an accepted registration of B", () => accepted(B, toB));
  await Bun.sleep(300);
  const bFirst = registrations.find((r) => r.session === B && r.at >= toB);
  out.bFirstTopics = bFirst?.topics;
  out.bFirstCarriesRT = bFirst?.topics.includes(RT) ?? false;
  out.bFirstCarriesA = bFirst !== undefined && bFirst.topics.some((t) => t === TA || t === `notifications.agent.${A}`);
  out.aBeforeForkCarriesRT = registrations.some((r) => r.session === A && r.topics.includes(RT));
}
if (MODE === "unheld") {
  out.a1CarriesRT = registrations.some((r) => r.session === A && r.visit === "A1" && r.topics.includes(RT));
  const toB = at();
  await switchTo(B, "B", "new");
  out.bCarriesRT = registrations.some((r) => r.session === B && r.at >= toB && r.topics.includes(RT));
  out.aUnsubscribedRT = requests.some((line) => line.includes("/v1/interests/unsubscribe") && line.includes(A) && line.includes(RT));
  const toA = at();
  await switchTo(A, "A2", "resume");
  await Bun.sleep(1500);
  out.a2CarriesRT = registrations.some((r) => r.session === A && r.at >= toA && r.topics.includes(RT));
  out.a2Registrations = registrations.filter((r) => r.session === A && r.at >= toA).map((r) => `${r.status}:${r.topics.map((t) => t.split(".").slice(-1)[0]).join(",")}`);
  out.a2Claims = requests.filter((line) => line.startsWith("A2 ") && line.includes("/v1/roles"));
}
out.waitFailures = waitFailures;
out.registrations = registrations.map((r) => `${r.visit}:${r.session === A ? "a" : "b"}@${r.at}/${r.status} ${r.topics.map((t) => t.split(".").slice(-1)[0]).join(",")}`);
out.requests = requests;
out.notices = notices;
console.log(`tester-real-report ${JSON.stringify(out)}`);
process.exit(0);
