/** @stack real Dispatch HTTP, the actual Legion gateway and separate PostgreSQL databases. */
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { z } from "zod";
import { dashboardOrigin } from "./api";
import { askNow, DEFINE_PROMPT, defineRule, keptRewrite, REWRITE_PROMPT, rewriteRule, seedProject, seedSurface, usesFeatureHarness } from "./ask-card";
import { modelRequests, releaseModelCalls, setModelRules } from "./fake-model-helpers";
import { stackValue } from "./harness-ports";
import { browserLegionSettings } from "./legion-harness-start";
import { sql, sqlAt } from "./psql";
import { expect, test } from "./test";

const uuid = z.string().uuid();
const shape = z.object({
  id: uuid,
  session: uuid,
  attempt: uuid,
  starts: z.number().int().positive(),
  endRequest: z.number().int().positive(),
  endCompleted: z.number().int().positive(),
});

async function featureRun(kind: "rewrite" | "define", ref: string) {
  const id = uuid.parse(ref);
  return sql(`select json_build_object('id',id,'session',session,'attempt',winning_attempt,
    'starts',starts,'endRequest',end_request_seq,'endCompleted',end_completed_seq)
    from harness_runs where kind='${kind}' and ref='${id}' and state='ended' and end_state='confirmed'`);
}

async function requireCommittedTurn(kind: "rewrite" | "define", run: z.infer<typeof shape>) {
  const settings = browserLegionSettings();
  const reader = readFileSync(settings.DISPATCH_HARNESS_READER_DSN_FILE, "utf8").trim();
  const { id, session, attempt, endRequest, endCompleted } = run;
  const delivery = `${kind}:${id}`;
  const evidence = await sqlAt(reader, [`select json_build_object(
    'roots', (select count(*) from sessions where owner='service:dispatch' and create_key='run:${id}'),
    'workspaceFree', s.workspace is null and s.parent_id is null,
    'winningAttempt',s.creation_attempt,
    'inputs', (select count(*) from events where session_id=s.id and kind='input'),
    'turns', (select count(*) from events where session_id=s.id and kind='turn_started'),
    'matchingEnd', (select count(*) from events e join events i on i.session_id=e.session_id
      and i.kind='input' and i.delivery_id='${delivery}'
      and (e.body -> 'input_seqs') @> jsonb_build_array(i.seq)
      where e.session_id=s.id and e.kind='turn_ended'),
    'close', (select count(*) from events where session_id=s.id and kind='close_requested' and seq=${endRequest} and delivery_id='run-end:${id}'),
    'ended', (select count(*) from events where session_id=s.id and kind='session_ended' and seq=${endCompleted})
  ) from sessions s where s.id='${session}'`]);
  expect(JSON.parse(evidence)).toEqual({roots:1,workspaceFree:true,winningAttempt:attempt,inputs:1,turns:1,matchingEnd:1,close:1,ended:1});
  expect(endCompleted).toBeGreaterThan(endRequest);
}

async function liveRunGrant(session: string): Promise<(status: number) => Promise<void>> {
  const settings = browserLegionSettings();
  const reader = new URL(readFileSync(settings.DISPATCH_HARNESS_READER_DSN_FILE, "utf8").trim());
  const local = stackValue(process.env, "DATABASE_URL");
  if (local === undefined || process.env.PLAYWRIGHT_BASE_URL) throw new Error("requires the private local PostgreSQL fixture");
  const owner = new URL(local);
  if (owner.host !== reader.host || owner.hostname !== "127.0.0.1" || !/^\/rig_harness_[a-f0-9]{16}$/.test(reader.pathname)) {
    throw new Error("the feature grant check only reads the private harness fixture");
  }
  owner.pathname = reader.pathname;
  const id = uuid.parse(session);
  // Only the fixture database owner can read this. Do not pass the header to
  // Playwright's request recorder or include it in assertion output.
  const authorization = await sqlAt(owner.toString(), [`select h.value
    from session_mcp_servers m cross join lateral jsonb_array_elements(m.servers) server
    cross join lateral jsonb_each_text(server -> 'headers') h
    where m.session='${id}' and server->>'name'='dispatch' and lower(h.key)='authorization'`]);
  if (!/^Bearer dhr_[A-Za-z0-9_-]{43}$/.test(authorization)) throw new Error("the fixture did not store a single scoped grant");
  return async (status) => {
    const result = await fetch(settings.DISPATCH_MCP_URL, {
      method: "POST",
      headers: { Authorization: authorization, Accept: "application/json, text/event-stream", "Content-Type":"application/json" },
      body: JSON.stringify({jsonrpc:"2.0",id:1,method:"tools/list"}),
      signal: AbortSignal.timeout(5_000),
    });
    await result.arrayBuffer();
    expect(result.status, "same committed session grant before and after terminal work").toBe(status);
  };
}

test("TestRewriteAndDefineOnHarness", async ({ context }) => {
  test.setTimeout(100_000);
  test.skip(process.env.DISPATCH_E2E_LEGION_HARNESS !== "1", "requires the real local harness");
  const api = context.request;
  await seedProject();
  const seeded = await seedSurface("reading pane");
  const original = await askNow(seeded.askId);
  const rewritten = await keptRewrite(seeded.askId);
  const words = "flip audit";
  const meaning = "The comparison between the ledger and its mirror.";
  const define = defineRule(words, meaning, []);
  const bad = JSON.stringify({ body: "Should we move the ledger now?", options: [], multiple: false });
  await setModelRules([
    { ...rewriteRule(bad), once: true },
    rewriteRule(rewritten),
    { ...define, reply: { ...define.reply, held: true } },
  ]);

  const rewrite = await api.post(`/api/v1/asks/${seeded.askId}/rewrites`,{headers:{Origin:dashboardOrigin}});
  expect(rewrite.status()).toBe(202);
  await expect.poll(async () => (await askNow(seeded.askId)).rewrite?.state, {timeout:30_000}).toBe("rewritten");
  expect((await askNow(seeded.askId)).question).not.toBe(original.question);
  await expect.poll(() => featureRun("rewrite", seeded.askId), {timeout:30_000}).not.toBe("");
  const rewriteRun = shape.parse(JSON.parse(await featureRun("rewrite", seeded.askId)));
  await requireCommittedTurn("rewrite", rewriteRun);

  const request = { headers: { Origin:dashboardOrigin,"Idempotency-Key": `c10:${randomUUID()}` }, data: { ask_id: seeded.askId, words: [words] } };
  const first = await api.post("/api/v2/definitions", request);
  expect(first.status()).toBe(201);
  const id = z.object({id:uuid}).parse(await first.json()).id;
  const again = await api.post("/api/v2/definitions", request);
  expect(again.status()).toBe(201);
  expect(z.object({id:uuid}).parse(await again.json()).id).toBe(id);
  await expect.poll(() => sql(`select session from harness_runs where id='${id}' and session is not null`),
    {timeout:30_000}).not.toBe("");
  const sameGrant = await liveRunGrant(await sql(`select session from harness_runs where id='${id}'`));
  await sameGrant(200);
  await expect.poll(releaseModelCalls, {timeout:30_000}).toBe(1);
  await expect.poll(async () => {
    const response = await api.get(`/api/v2/definitions/${id}`);
    expect(response.status()).toBe(200);
    return z.object({definitions:z.array(z.object({meaning:z.string()}))}).parse(await response.json()).definitions.map(d=>d.meaning);
  }, {timeout:30_000}).toEqual([meaning]);
  await expect.poll(() => featureRun("define", id), {timeout:30_000}).not.toBe("");
  await requireCommittedTurn("define",shape.parse(JSON.parse(await featureRun("define",id))));
  await sameGrant(401);
  const calls = await modelRequests();
  const rewrites = calls.filter(call=>call.text.includes(REWRITE_PROMPT));
  expect(rewrites).toHaveLength(2);
  expect(rewrites[1]?.text).toContain("option_count");
  for (const call of rewrites) expect(usesFeatureHarness(call.body, "mcp__dispatch__submit_rewrite")).toBe(true);
  const definitions = calls.filter(call=>call.text.includes(DEFINE_PROMPT));
  expect(definitions).toHaveLength(1);
  expect(usesFeatureHarness(definitions[0]?.body, "mcp__dispatch__record_definitions")).toBe(true);
});

test("TestRewriteAndDefineKeepTheirLoopWithoutTheHarness", async ({ context }) => {
  test.skip(process.env.DISPATCH_E2E_LEGION_HARNESS === "1", "proves the unconfigured reviewer path");
  test.setTimeout(90_000);
  const api = context.request;
  await seedProject();
  const seeded = await seedSurface("reading pane");
  const original = await askNow(seeded.askId);
  await setModelRules([rewriteRule(await keptRewrite(seeded.askId)), defineRule("flip audit", "The legacy reviewer result.", [])]);
  const request = {headers:{Origin:dashboardOrigin}};
  const rewrite = await api.post(`/api/v1/asks/${seeded.askId}/rewrites`,request);
  expect(rewrite.status()).toBe(202);
  const defined = await api.post("/api/v2/definitions",{...request,data:{ask_id:seeded.askId,words:["flip audit"]}});
  expect(defined.status()).toBe(201);
  const id = z.object({id:uuid}).parse(await defined.json()).id;
  await expect.poll(async () => (await askNow(seeded.askId)).rewrite?.state, {timeout:30_000}).toBe("rewritten");
  expect((await askNow(seeded.askId)).question).not.toBe(original.question);
  await expect.poll(async () => {
    const response = await api.get(`/api/v2/definitions/${id}`);
    expect(response.status()).toBe(200);
    return z.object({definitions:z.array(z.object({meaning:z.string()}))}).parse(await response.json()).definitions.map(d=>d.meaning);
  }, {timeout:30_000}).toEqual(["The legacy reviewer result."]);
  expect(await sql(`select count(*) from harness_runs where ref in ('${uuid.parse(seeded.askId)}','${id}')`)).toBe("0");
  const calls = await modelRequests();
  for (const [prompt,tool] of [[REWRITE_PROMPT,"submit_rewrite"],[DEFINE_PROMPT,"record_definitions"]]) {
    const selected=calls.filter(call=>call.text.includes(prompt));
    expect(selected).toHaveLength(1);
    expect(usesFeatureHarness(selected[0]?.body,`mcp__dispatch__${tool}`)).toBe(false);
  }
});
