import { parseArgs } from "node:util";
import type { AskUrgency } from "@legion/contracts";
import type { AskV2 as Ask, PageOfAskV2 } from "@legion/contracts/dispatch-api-v2";
import { DISPATCH_ASK_QUESTION_MAX_UNITS } from "@legion/contracts/dispatch-tools";
import type { Result } from "../../web/src/api/paths";
import type { Actor } from "../../web/src/api/types";
import { wholeList } from "../../web/src/api/whole-list";

type Scope = { public_projects: string[]; issues: string[] };
type Writer = { login: string } | { as: "agent"; actor: Actor };

type Row<T> = Extract<T, readonly unknown[]>[number];
type Issue = Result<"/api/v1/issues/{key}", "get">;
type Comment = Row<Result<"/api/v1/issues/{key}/comments", "get">>;
type Artifact = Result<"/api/v1/issues/{key}/artifacts", "get">[number];
type Thread = Row<Result<"/api/v1/issues/{key}/messages", "get">>;
type Checks = Result<"/api/v1/issues/{key}/results", "get">;
type Blocks = Result<"/api/v1/artifacts/{id}/blocks", "get">;
type DocumentText = Result<"/api/v1/issues/{key}/artifacts/{slug}/text", "get">;
type Projects = Result<"/api/v1/projects", "get">;

const LOADER: Writer = {
  actor: {
    id: "preview-copy",
    kind: "session",
    origin: { session_title: "Preview copy (INFRA-6968)" },
  },
  as: "agent",
};
const PERSON: Writer = { login: "preview-copy" };
const PLACEHOLDER_TITLE = "Not in this copy: the preview copies only the issues its scope names";
const CREDENTIAL =
  /(?<![A-Za-z0-9])(?:(?:gh[pousr]_|github_pat_)[A-Za-z0-9._-]{20,}|(?:sk-|dsp_|ddsat_|ddpat_|ddapp_|ya29\.|xox[a-z]-|glpat-|npm_)[A-Za-z0-9_-]{20,}|AIza[A-Za-z0-9_-]{35,}|(?:AKIA|ASIA)[A-Z0-9]{16}(?![A-Za-z0-9])|tskey-[a-z]+-[A-Za-z0-9-]{10,})|-----BEGIN [A-Z ]*PRIVATE KEY-----/;

class ScopeRefused extends Error {}

const { values } = parseArgs({
  options: { preview: { type: "string" }, scope: { type: "string" } },
});
if (!values.scope || !values.preview)
  throw new Error("usage: bun preview-copy.ts --scope <scope.json> --preview <address>");
const scope: Scope = await Bun.file(values.scope).json();
process.env.PLAYWRIGHT_BASE_URL = new URL(values.preview).origin;
delete process.env.E2E_AGENT_TOKEN;
const api = await import("../api");

const keyRule = /^([A-Z][A-Z0-9]{1,9})-([1-9][0-9]*)$/;
function keyParts(key: string): { project: string; number: number } {
  const match = keyRule.exec(key);
  if (!match) throw new ScopeRefused(`${key} is no issue key`);
  return { number: Number(match[2]), project: match[1] };
}
const started = Date.now();
const log = (step: string, fields: Record<string, unknown> = {}) =>
  console.log(
    JSON.stringify({ step, s: Math.round((Date.now() - started) / 100) / 10, ...fields })
  );

function checkScope(): void {
  for (const key of scope.issues) {
    const { project } = keyParts(key);
    if (!scope.public_projects.includes(project)) {
      throw new ScopeRefused(
        `${key}: its project ${project} is not in public_projects; nothing of it is read or copied`
      );
    }
  }
}

async function prod<T>(path: string, version: "v1" | "v2" = "v1"): Promise<T> {
  const named = /^issues\/([A-Z][A-Z0-9]*)-[0-9]+/.exec(path);
  if (named && !scope.public_projects.includes(named[1]))
    throw new ScopeRefused(`a read of ${path} names project ${named[1]}`);
  const child = Bun.spawn(["dispatch", "api", "--path", `/api/${version}/${path}`], {
    stderr: "pipe",
    stdin: "ignore",
    stdout: "pipe",
  });
  const [text, error, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0)
    throw new Error(`production GET ${path}: dispatch api exited ${code}: ${error.trim()}`);
  return JSON.parse(text) as T;
}

function writerOf(
  actor: { kind?: string; id?: string; origin?: object | null } | null | undefined
): Writer {
  if (actor?.kind === "user" && typeof actor.id === "string") return { login: actor.id };
  if (actor?.kind === "session" && typeof actor.id === "string") {
    const origin = Object.fromEntries(
      Object.entries(actor.origin ?? {}).filter(
        ([, value]) => typeof value === "string" && value !== ""
      )
    ) as Actor["origin"];
    return { actor: { id: actor.id, kind: "session", origin }, as: "agent" };
  }
  return LOADER;
}

type Tally = {
  copied: Record<string, number>;
  left_out: Record<string, number>;
  refused: string[];
};
const tallies = new Map<string, Tally>();
function tally(key: string): Tally {
  const found = tallies.get(key);
  if (found !== undefined) return found;
  const made: Tally = { copied: {}, left_out: {}, refused: [] };
  tallies.set(key, made);
  return made;
}
function count(bucket: Record<string, number>, what: string): void {
  bucket[what] = (bucket[what] ?? 0) + 1;
}

function admitted(key: string, kind: string, item: object): boolean {
  const { deleted_at, visibility } = item as { deleted_at?: string | null; visibility?: string };
  if (deleted_at) count(tally(key).left_out, `${kind}: deleted`);
  else if (visibility === "author") count(tally(key).left_out, `${kind}: author visibility`);
  else return true;
  return false;
}

async function written<B extends object, T>(
  key: string,
  kind: string,
  body: B,
  writer: Writer,
  send: (body: B, writer: Writer) => Promise<T>
): Promise<T | undefined> {
  const actor = "actor" in writer ? writer.actor : undefined;
  let shaped = false;
  JSON.stringify({ actor, body }, (_, value: unknown) => {
    if (typeof value === "string" && CREDENTIAL.test(value)) shaped = true;
    return value;
  });
  if (shaped) {
    count(tally(key).left_out, `${kind}: credential shape`);
    return undefined;
  }
  return send(body, writer);
}

function said(error: unknown): string {
  if (error instanceof api.ApiError) return `${error.status} ${error.code}`.trim();
  return error instanceof Error ? error.message : String(error);
}

const ids = new Map<string, string>();
const itemRef =
  /dispatch:\/\/([A-Z][A-Z0-9]*-[0-9]+)\/(comment|ask|message)\/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})/g;
const rewrite = (text: string) =>
  text.replace(itemRef, (whole, key, kind, id) =>
    ids.has(id) ? `dispatch://${key}/${kind}/${ids.get(id)}` : whole
  );

function fitted(text: string): string {
  if (text.length <= DISPATCH_ASK_QUESTION_MAX_UNITS) return text;
  const head = text.slice(0, DISPATCH_ASK_QUESTION_MAX_UNITS - 1).replace(/[\uD800-\uDBFF]$/, "");
  const space = head.search(/\s\S*$/);
  const kept = space > head.length / 2 ? head.slice(0, space) : head;
  return `${kept.trimEnd()}…`;
}

async function ensureProject(project: string): Promise<void> {
  const row = (await prod<Projects>("projects")).find((p) => p.key === project);
  const body = { default_assignee: "preview-copy", key: project, name: row?.name ?? project };
  try {
    await written(project, "project", body, PERSON, (b, w) => api.createProject(b, w));
    log("project", { project });
  } catch (error) {
    if (!(error instanceof api.ApiError && error.code === "PROJECT_EXISTS")) throw error;
  }
}

async function nextNumber(project: string): Promise<number> {
  return (await api.listIssues(project, LOADER)).length + 1;
}

async function fillTo(project: string, number: number): Promise<void> {
  const next = await nextNumber(project);
  if (next > number)
    throw new Error(
      `${project}-${number} exists in the preview: copy each issue once, into a fresh preview`
    );
  const queue = Array.from({ length: number - next }, (_, i) => next + i);
  const worker = async () => {
    for (let n = queue.shift(); n !== undefined; n = queue.shift()) {
      const placeholder = { force: true, project, title: PLACEHOLDER_TITLE };
      const made = await written(project, "placeholder", placeholder, LOADER, (b, w) =>
        api.createIssue(b, w)
      );
      if (made === undefined) throw new Error("the placeholder was not written");
      await written(project, "placeholder", { assignee: null, status: "done" }, LOADER, (b, w) =>
        api.patchIssue(made.key, b, w)
      );
    }
  };
  await Promise.all(Array.from({ length: 8 }, worker));
  if ((await nextNumber(project)) !== number)
    throw new Error(`the placeholders below ${project}-${number} did not end at it`);
  log("placeholders", { from: `${project}-${next}`, to: `${project}-${number - 1}` });
}

async function anchorOn(
  copyDocument: string,
  source: Comment,
  slug: string,
  key: string
): Promise<{ artifact: string; quote: string; occurrence?: number } | undefined> {
  const quote = source.anchor?.quote;
  if (typeof quote !== "string" || quote === "")
    throw new Error("the comment's anchor holds no quote");
  const markdown = (await api.getIssueArtifactText(key, slug, LOADER)).markdown ?? "";
  const places: number[] = [];
  for (let at = markdown.indexOf(quote); at !== -1; at = markdown.indexOf(quote, at + 1))
    places.push(at);
  if (places.length === 0) return undefined;
  if (places.length === 1) return { artifact: copyDocument, quote };
  const blocks = await prod<Blocks>(`artifacts/${source.anchor?.artifact_id}/blocks`);
  const kind = blocks.find((block) => block.id === source.anchor?.block_id)?.type;
  const heading = (at: number) =>
    /^#{1,6}\s/.test(markdown.slice(markdown.lastIndexOf("\n", at) + 1));
  const fitting = places
    .map((at, occurrence) => ({ at, occurrence }))
    .filter(({ at }) => heading(at) === (kind === "heading"));
  if (fitting.length !== 1)
    throw new Error(
      `the quote stands ${places.length} times and ${fitting.length} fit a ${kind ?? "missing"} block`
    );
  return { artifact: copyDocument, occurrence: fitting[0].occurrence, quote };
}

const everyAsk = wholeList<PageOfAskV2, Ask>({
  keptChanging: "the asks of the issue kept changing while they were read",
  keyOf: ({ id }) => id,
  limit: 20,
  rowsOf: ({ items }) => items,
});

function asksOf(key: string): Promise<readonly Ask[]> {
  return everyAsk(({ limit, offset }) =>
    prod<PageOfAskV2>(`issues/${key}/asks?include=thread&limit=${limit}&offset=${offset}`, "v2")
  );
}

async function copyIssue(key: string): Promise<void> {
  const t = tally(key);
  const issue = await prod<Issue>(`issues/${key}`);
  const [comments, asks, artifacts, threads] = await Promise.all([
    prod<Comment[]>(`issues/${key}/comments`),
    asksOf(key),
    prod<Artifact[]>(`issues/${key}/artifacts`),
    prod<Thread[]>(`issues/${key}/messages`),
  ]);
  const checks: NonNullable<Checks["checks"]> = issue.verification_artifact_id
    ? ((await prod<Checks>(`issues/${key}/results`)).checks ?? [])
    : [];
  const documents = artifacts.filter(
    (a) =>
      a.kind === "doc" && [issue.primary_artifact_id, issue.verification_artifact_id].includes(a.id)
  );
  for (const artifact of artifacts)
    if (!documents.includes(artifact)) count(t.left_out, `artifact ${artifact.kind}`);
  if (issue.children?.length) t.left_out.children = issue.children.length;
  const texts = new Map<string, string>();
  for (const doc of documents)
    texts.set(
      doc.id,
      (await prod<DocumentText>(`issues/${key}/artifacts/${doc.slug}/text`)).markdown
    );
  const copied = new Set(documents.map((doc) => doc.id));

  const { project, number } = keyParts(key);
  await ensureProject(project);
  await fillTo(project, number);
  const priority = issue.priority ?? null;
  const create = {
    force: true,
    priority: priority === null ? undefined : Math.max(priority, 1),
    project,
    title: issue.title,
  };
  const made = await written(key, "issue", create, writerOf(issue.created_by), (b, w) =>
    api.createIssue(b, w)
  );
  if (made?.key !== key) throw new Error(`made ${made?.key ?? "nothing"}, not ${key}`);
  if (priority === 0)
    await written(key, "issue", { priority: 0 }, PERSON, (b, w) => api.patchIssue(key, b, w));
  count(t.copied, "issue");

  type Event = { at: string; order: number; what: string; run: () => Promise<void> };
  const events: Event[] = [];
  const at = (when: string, what: string, run: () => Promise<void>) =>
    events.push({ at: when, order: events.length, run, what });
  const copyOf = new Map<string, { id: string; slug: string }>();
  const skipped = new Set<string>();

  const inBlock = (ask: Ask) =>
    Boolean(ask.block_id) &&
    copied.has(ask.block_artifact?.id ?? "") &&
    (texts.get(ask.block_artifact?.id ?? "") ?? "").includes(`{#${ask.block_id}`);
  for (const doc of documents) {
    const writer = writerOf(doc.versions?.at(-1)?.authors?.[0] ?? doc.created_by);
    at(doc.created_at, `document ${doc.slug}`, async () => {
      if (!admitted(key, "document", doc)) return;
      const same = (await api.listIssueArtifacts(key, LOADER)).find((a) => a.name === doc.name);
      const token =
        same === undefined
          ? undefined
          : (await api.getIssueArtifactText(key, same.slug, LOADER)).token;
      const upload = {
        content: texts.get(doc.id) ?? "",
        name: doc.name,
        ...(token ? { precondition: { document: token } } : {}),
      };
      const uploaded = await written(key, "document", upload, writer, (b, w) =>
        api.createIssueArtifact(key, b, w)
      );
      if (uploaded === undefined) return;
      copyOf.set(doc.id, { id: uploaded.artifact.id, slug: uploaded.artifact.slug });
      count(t.copied, "document");
      const opened = asks.filter((ask) => inBlock(ask) && ask.block_artifact?.id === doc.id);
      for (const deadline = Date.now() + 30_000; opened.length > 0; ) {
        const now = await api.listIssueAsks(key, LOADER);
        const byBlock = new Map(
          now
            .filter((ask) => ask.block_artifact?.id === uploaded.artifact.id)
            .map((ask) => [ask.block_id, ask.id])
        );
        if (opened.every((ask) => byBlock.has(ask.block_id))) {
          for (const ask of opened) ids.set(ask.id, byBlock.get(ask.block_id) as string);
          break;
        }
        if (Date.now() > deadline)
          throw new Error(`the copy opened no ask for some blocks of ${doc.slug}`);
        await Bun.sleep(250);
      }
    });
  }

  for (const ask of asks) {
    const on = ask.block_artifact?.id ?? ask.artifact_id ?? ask.approval?.artifact_id;
    if (on && !copied.has(on)) {
      count(t.left_out, "ask on a document not copied");
      skipped.add(ask.id);
    } else if (!admitted(key, "ask", ask)) {
      skipped.add(ask.id);
    } else if (!inBlock(ask)) {
      at(ask.created_at, `ask ${ask.id.slice(0, 8)}`, async () => {
        const writer = writerOf(ask.author);
        let opened: string | undefined;
        if (ask.kind === "approval") {
          const document = copyOf.get(ask.approval?.artifact_id ?? "")?.id;
          if (document === undefined) throw new Error("the approval's document is not in the copy");
          const after = ask.question.replace(/^Approve [\s\S]*? \(version \d+\)\? /, "");
          const whole = after === ask.question ? null : rewrite(after);
          const summary = whole === null ? null : fitted(whole);
          const request = {
            include_verification: (ask.approval?.documents?.length ?? 1) > 1,
            summary,
          };
          const requested = await written(key, "ask", request, writer, (b, w) =>
            api.requestApproval(document, b, w)
          );
          opened = requested?.ask?.id;
          if (requested !== undefined && opened === undefined)
            count(t.left_out, "approval request: its documents already stand approved in the copy");
          if (opened !== undefined && summary !== whole)
            count(t.left_out, `approval summary past ${DISPATCH_ASK_QUESTION_MAX_UNITS} units`);
        } else {
          const question = {
            kind: ask.kind,
            multiple: ask.multiple,
            options: (ask.options ?? []).map((option) => ({
              description: option.description ?? "",
              label: option.label,
            })),
            question: rewrite(ask.question),
            urgency: ask.urgency as AskUrgency,
          };
          const document = ask.artifact_id ? copyOf.get(ask.artifact_id)?.id : undefined;
          if (ask.artifact_id && document === undefined)
            throw new Error("its document is not in the copy");
          const row = await written(key, "ask", question, writer, (b, w) =>
            document === undefined
              ? api.seedAskWithQuestion(key, b, w, fitted(b.question))
              : api.createArtifactAsk(document, b, w)
          );
          opened = row?.id;
        }
        if (opened === undefined) {
          skipped.add(ask.id);
          return;
        }
        ids.set(ask.id, opened);
        count(t.copied, "ask");
      });
    }
    for (const answer of ask.thread?.answers ?? []) {
      at(answer.at, `answer ${ask.id.slice(0, 8)}`, async () => {
        if (skipped.has(ask.id)) {
          count(t.left_out, "answer under an item not copied");
          return;
        }
        const copy = ids.get(ask.id);
        if (copy === undefined) throw new Error("the ask is not in the copy");
        const selected = answer.selected ?? [];
        const text = typeof answer.text === "string" ? rewrite(answer.text) : null;
        for (let attempt = 1; ; attempt++) {
          const now = (await api.getAsk(copy, LOADER)).ask;
          const body = {
            expected_answer_at: now.answer?.at ?? null,
            expected_edited_at: now.edited_at ?? null,
            selected,
            text,
          };
          try {
            const sent = await written(key, "answer", body, { login: answer.user }, (b, w) =>
              api.answerAsk(copy, b, w)
            );
            if (sent !== undefined) count(t.copied, "answer");
            break;
          } catch (error) {
            if (!(error instanceof api.ApiError) || error.code !== "ASK_EDITED" || attempt === 3)
              throw error;
            await Bun.sleep(500 * attempt);
          }
        }
      });
    }
    if (ask.resolution) {
      const resolution = ask.resolution;
      at(resolution.at, `resolve ${ask.id.slice(0, 8)}`, async () => {
        if (skipped.has(ask.id)) {
          count(t.left_out, "resolution under an item not copied");
          return;
        }
        const copy = ids.get(ask.id);
        if (copy === undefined) throw new Error("the ask is not in the copy");
        const writer = writerOf(resolution.actor);
        const sent =
          resolution.kind === "declined"
            ? await written(
                key,
                "resolution",
                { reason: resolution.reason ?? "" },
                writer,
                (b, w) => api.declineAsk(copy, b, w)
              )
            : await written(
                key,
                "resolution",
                {
                  kind: (resolution.kind === "withdrawn" ? "retracted" : resolution.kind) as
                    | "resolved"
                    | "retracted",
                  reason: rewrite(resolution.reason ?? ""),
                },
                writer,
                (b, w) => api.resolveAsk(copy, b, w)
              );
        if (sent !== undefined) count(t.copied, "resolution");
      });
    }
  }

  for (const comment of comments) {
    const anchored = comment.artifact_id ?? comment.anchor?.artifact_id;
    at(comment.created_at, `comment ${comment.id.slice(0, 8)}`, async () => {
      if (anchored && !copied.has(anchored)) {
        count(t.left_out, "comment on a document not copied");
        skipped.add(comment.id);
        return;
      }
      if (skipped.has(comment.reply_to ?? "") || skipped.has(comment.ask_id ?? "")) {
        count(t.left_out, "comment under an item not copied");
        skipped.add(comment.id);
        return;
      }
      if (!admitted(key, "comment", comment)) {
        skipped.add(comment.id);
        return;
      }
      const replyTo = comment.reply_to ? ids.get(comment.reply_to) : undefined;
      const askId = comment.ask_id ? ids.get(comment.ask_id) : undefined;
      if ((comment.reply_to && !replyTo) || (comment.ask_id && !askId))
        throw new Error("the comment it answers, or its ask, is not in the copy");
      let anchor: Awaited<ReturnType<typeof anchorOn>>;
      if (anchored) {
        const document = copyOf.get(anchored);
        if (document === undefined) throw new Error("its document is not in the copy");
        anchor = await anchorOn(document.id, comment, document.slug, key);
        if (anchor === undefined)
          count(t.left_out, "comment anchor: quote gone from the newest text");
      }
      const body = {
        anchor,
        ask_id: askId,
        body: rewrite(comment.body),
        reply_to: replyTo,
        turn: comment.turn ?? undefined,
      };
      const row = await written(key, "comment", body, writerOf(comment.author), (b, w) =>
        api.createComment(key, b, w)
      );
      if (row === undefined) {
        skipped.add(comment.id);
        return;
      }
      ids.set(comment.id, row.id);
      count(t.copied, "comment");
    });
    if (comment.resolved && comment.resolved_at) {
      at(comment.resolved_at, `resolve comment ${comment.id.slice(0, 8)}`, async () => {
        const copy = ids.get(comment.id);
        if (copy === undefined) {
          if (!skipped.has(comment.id)) throw new Error("the comment is not in the copy");
          count(t.left_out, "comment resolution under an item not copied");
          return;
        }
        const sent = await written(
          key,
          "comment resolution",
          {},
          writerOf(comment.resolved_by),
          (_, w) => api.resolveComment(copy, w)
        );
        if (sent !== undefined) count(t.copied, "comment resolution");
      });
    }
  }

  for (const thread of threads) {
    for (const message of [thread.message, ...(thread.replies ?? [])]) {
      at(message.created_at, `message ${message.id.slice(0, 8)}`, async () => {
        if (skipped.has(message.in_reply_to ?? "")) {
          count(t.left_out, "message under an item not copied");
          skipped.add(message.id);
          return;
        }
        if (!admitted(key, "message", message)) {
          skipped.add(message.id);
          return;
        }
        const inReplyTo = message.in_reply_to ? ids.get(message.in_reply_to) : undefined;
        if (message.in_reply_to && !inReplyTo)
          throw new Error("the message it answers is not in the copy");
        const delivery =
          message.in_reply_to || !message.target ? undefined : message.deliveries?.[0]?.delivery;
        if (!message.in_reply_to && message.target && !delivery)
          throw new Error(`its root targets ${message.target} with no recorded delivery mode`);
        const body = {
          body: rewrite(message.body),
          delivery,
          in_reply_to: inReplyTo,
          target: delivery === undefined ? undefined : message.target,
        };
        const row = await written(key, "message", body, writerOf(message.author), (b, w) =>
          api.createMessage(key, b, w)
        );
        if (row === undefined) {
          skipped.add(message.id);
          return;
        }
        ids.set(message.id, row.id);
        count(t.copied, "message");
      });
    }
  }

  for (const check of checks) {
    for (const result of check.results ?? []) {
      if (result.check_issue_key !== key || result.issue_key !== key) {
        count(t.left_out, "result recorded by or on another issue");
        continue;
      }
      at(result.created_at, `result ${check.block_id}`, async () => {
        const document = copyOf.get(result.check_artifact_id ?? "");
        if (document === undefined) throw new Error("its Verification document is not in the copy");
        const body = {
          check: `dispatch://${key}/artifact/${document.slug}#b-${result.check_block_id}`,
          commit: result.commit_sha,
          excluded: result.excluded || undefined,
          failed: result.failed || undefined,
          negative_control: result.negative_control || undefined,
          observed: result.observed || undefined,
          role: result.role,
          run: result.run || undefined,
          skipped: result.skipped || undefined,
          surface: result.surface || undefined,
          verdict: result.verdict,
        };
        const sent = await written(key, "result", body, writerOf(result.actor), (b, w) =>
          api.recordCheckResult(key, b, w)
        );
        if (sent !== undefined) count(t.copied, "result");
      });
    }
  }

  events.sort((a, b) => (a.at === b.at ? a.order - b.order : a.at < b.at ? -1 : 1));
  for (const event of events) {
    try {
      await event.run();
    } catch (error) {
      t.refused.push(`${event.what} (${event.at}): ${said(error)}`);
    }
  }
  const parent = issue.parent;
  if (parent && scope.issues.includes(parent)) {
    await written(key, "issue", { parent }, PERSON, (b, w) => api.patchIssue(key, b, w)).catch(
      (error) => t.refused.push(`parent ${parent}: ${said(error)}`)
    );
  }
  if (issue.status && issue.status !== "triage") {
    await written(key, "issue", { status: issue.status }, PERSON, (b, w) =>
      api.patchIssue(key, b, w)
    ).catch((error) => t.refused.push(`status ${issue.status}: ${said(error)}`));
  }
  log("issue", { key, ...t, refused: t.refused.length });
}

try {
  checkScope();
  const order = [...scope.issues].sort((a, b) => keyParts(a).number - keyParts(b).number);
  for (const key of order) await copyIssue(key);
  console.log(
    `PREVIEW-COPIED ${JSON.stringify({ preview: process.env.PLAYWRIGHT_BASE_URL, issues: Object.fromEntries(tallies) })}`
  );
} catch (error) {
  console.error(`PREVIEW-COPY-REFUSED ${said(error)}`);
  process.exit(error instanceof ScopeRefused ? 2 : 1);
}
