import type { Page, TestInfo } from "@playwright/test";
import {
  answerAsk, createAsk, createComment, createIssueArtifact, editArtifact,
  getIssueResults, listComments, listIssueAsks, recordCheckResult,
} from "../api";
import { seedMissingEvidence } from "../fixtures/redesign/missing-evidence";
import { seedOutlinePaging } from "../fixtures/redesign/outline-paging";
import { seedLongExchange } from "../fixtures/redesign/long-exchange";
import { seedPerformance } from "../fixtures/redesign/perf-seed";
import { seedResultPaging } from "../fixtures/redesign/result-paging";
import { asFixtureAgent, requirement, seedOwner, wordsAtLength } from "../fixtures/redesign/shape";
import type { ExpectedNode, FixtureName, ScenarioFixture, ScenarioSource } from "./scenario-types";

async function ordinary(): Promise<ScenarioFixture> {
  const statement = wordsAtLength(2_000, "Amber statement head", "Amber statement tail.");
  const owner = await seedOwner("TABS", requirement("r-one", statement) + requirement("r-two", "Birch statement has no recorded decision."));
  const reference = `dispatch://${owner.key}/spec#b-r-one`;
  await editArtifact(owner.artifact.id, { ops: [{ after: "end", op: "insert", markdown:
    `\n:::decision{#d-one shaped="${reference}" uncertainty="medium" uncertainty_reason="Synthetic measurement may change."}\nCedar recorded decision words.\n:::\n`,
  }] }, asFixtureAgent);
  const resource = (await createIssueArtifact(owner.key, { content: "# Synthetic notes\n\nDune document words.\n", name: "synthetic-notes.md" })).artifact;
  const open = await createAsk(owner.key, { options: [{ label: "Amber" }, { label: "Birch" }], question: "Elm open question?", urgency: "med" }, asFixtureAgent);
  const answered = await createAsk(owner.key, { question: "Fern answered question?", urgency: "med" }, asFixtureAgent);
  await answerAsk(answered.id, { expected_edited_at: null, selected: [], text: "Grove recorded answer." });
  const preview = await createAsk(owner.key, { question: "Synthetic preview limits: one-node editing comes with the node write path. Node operations, node anchors, criterion write, lens v2, size field, folder resource, the sliced renderer and page width are pending until their supported paths are ready.", urgency: "med" }, asFixtureAgent);
  const post = await createComment(owner.key, { body: "Heath post words." });
  const reply = await createComment(owner.key, { body: "Iris immediate reply words.", reply_to: post.id });
  const nested = await createComment(owner.key, { body: "Jade deeper reply words.", reply_to: reply.id });
  const anchored = await createComment(owner.key, { anchor: { artifact: owner.artifact.id, quote: "Amber statement head" }, body: "Kelp anchored comment words." });
  const verification = (await createIssueArtifact(owner.key, { name: "verification.md", content:
    `:::check{#c-one serves="${reference} dispatch://${owner.key}/spec#b-r-two" surface="browser" when="before_merge" run="synthetic-read"}\nLime shared check words.\n:::\n`,
  })).artifact;
  await recordCheckResult(owner.key, { check: "c-one", commit: "a".repeat(40), negative_control: "A mis-parented observation fails.", observed: "Moss first observation.", role: "tester", verdict: "pass" }, asFixtureAgent);
  await recordCheckResult(owner.key, { check: "c-one", commit: "a".repeat(40), negative_control: "A dropped observation fails.", observed: "Nutmeg second observation.", role: "tester", verdict: "fail" }, asFixtureAgent);
  const node = (id: string, kind: string, words: string, parent?: string): ExpectedNode => ({ id, kind, words, parent });
  return {
    key: owner.key, mode: "document", spec: { id: owner.artifact.id, slug: owner.artifact.slug },
    resource: { id: resource.id, name: resource.name, slug: resource.slug },
    statements: [node(`${owner.artifact.slug}#b-r-one`, "requirement", statement), node(`${owner.artifact.slug}#b-r-two`, "requirement", "Birch statement has no recorded decision.")],
    decisions: [{ ...node(`${owner.artifact.slug}#b-d-one`, "decision", "Cedar recorded decision words."), author: "Synthetic writer" }],
    asks: [node(open.id, "ask", open.question), { ...node(answered.id, "ask", answered.question), answer: "Grove recorded answer." }],
    comments: [node(post.id, "comment", post.body), node(reply.id, "comment", reply.body, post.id), node(nested.id, "comment", nested.body, reply.id)],
    checks: [{ ...node(`${verification.slug}#b-c-one`, "check", "Lime shared check words."), block: "c-one", serves: [`${owner.artifact.slug}#b-r-one`, `${owner.artifact.slug}#b-r-two`], results: [] }],
    anchored: { ...node(anchored.id, "comment", anchored.body), quote: "Amber statement head" },
    previewQuestion: node(preview.id, "ask", preview.question), namedCommit: "a".repeat(40),
  };
}

async function refreshExpected(fixture: ScenarioFixture): Promise<ScenarioFixture> {
  const [comments, asks, results] = await Promise.all([
    listComments(fixture.key), listIssueAsks(fixture.key), getIssueResults(fixture.key),
  ]);
  const checks = (results.checks ?? []).map((check) => ({
    id: check.ref.slice(check.ref.lastIndexOf("/") + 1),
    block: check.block_id, kind: "check", words: check.text,
    serves: fixture.checks.find((held) => held.block === check.block_id)?.serves ?? fixture.statements.map((item) => item.id),
    results: (check.results ?? []).map((result) => ({ id: result.id, kind: "result", words: result.observed, time: result.created_at })),
    total: check.results?.length ?? 0,
  }));
  return {
    ...fixture, checks,
    comments: comments.filter((comment) => comment.anchor === null).map((comment) => ({ id: comment.id, kind: "comment", words: comment.body, parent: comment.answers ?? comment.reply_to ?? undefined, author: comment.author.id, time: comment.created_at })),
    asks: asks.filter((ask) => ask.id !== fixture.previewQuestion?.id).map((ask) => ({ id: ask.id, kind: "ask", words: ask.question, answer: ask.answer?.text ?? undefined, state: ask.state, selected: ask.answer?.selected ?? [] })),
  };
}

export function publicSource(page: Page, info: TestInfo): ScenarioSource {
  const cache = new Map<FixtureName, Promise<ScenarioFixture>>();
  const source: ScenarioSource = {
    surface: info.project.name === "iphone" ? { width: 390, height: 844, hasTouch: true } : { width: 1440, height: 900, hasTouch: false },
    capabilities: {},
    async record(name, value) { await info.attach(name, { body: JSON.stringify(value, null, 2), contentType: "application/json" }); },
    async request<T>(method: string, path: string, body?: object): Promise<T> {
      const response = await page.request.fetch(path, { method, data: body, headers: { Origin: new URL(page.url()).origin } });
      if (!response.ok()) throw new Error(`${method} ${path}: ${response.status()} ${await response.text()}`);
      return (response.status() === 204 ? undefined : await response.json()) as T;
    },
    load(name) {
      const held = cache.get(name);
      if (held !== undefined) return held;
      const seeded = (async () => {
        if (name === "performance") {
          const perf = await seedPerformance();
          return {
            key: perf.key, mode: "document" as const, spec: { id: perf.artifact.id, slug: perf.artifact.slug }, resource: { id: perf.artifact.id, slug: perf.artifact.slug, name: perf.artifact.name },
            statements: [], decisions: [], asks: [], comments: [], checks: [], anchored: { id: perf.onText.id, kind: "comment", words: perf.onText.body, quote: "Amber statement 1 keeps every word." },
          };
        }
        let fixture = await ordinary();
        if (name === "paging") {
          const paging = await seedOutlinePaging(fixture.key, "TABS");
          const exchange = await seedLongExchange(fixture.key);
          const branch = exchange.boundaries.find((item) => item.remaining === 147);
          if (branch?.parent === undefined) throw new Error("exchange shape lost its 197-child parent");
          fixture = { ...fixture, branch: { root: branch.parent, children: exchange.entries.filter((_, index) => exchange.parents[index] === 1).map((entry) => ({ id: entry.id, kind: "comment", words: entry.body, parent: branch.parent })) } };
          await source.record("paging-shape", { comments: paging.comments.length, exchange: exchange.entries.length });
        }
        if (name === "results") { await seedResultPaging(fixture.key); fixture = { ...fixture, namedCommit: "a".repeat(40) }; }
        if (name === "missing") await seedMissingEvidence(fixture.key);
        return refreshExpected(fixture);
      })();
      cache.set(name, seeded);
      return seeded;
    },
  };
  return source;
}
