/** Copies production issues into a running preview (README.md, "Copy").
 *
 *    bun e2e/preview/preview-copy.ts --scope e2e/preview/scope.json --preview http://127.0.0.1:8766/
 *
 *  The preview address is the harness itself, reached by `kubectl port-forward` (README.md, "Run
 *  it"). Production is read with GETs alone, by `dispatch api`, which carries the caller's own
 *  credential; this program reads no production token and sends none to the preview. Ordinary
 *  writes use the browser suite's client, e2e/api.ts. Recorded answers and declines use the
 *  harness's decision-history hook. The copy takes each scoped issue at its own key, its spec
 *  and Verification document at their newest text, its asks with their answers and resolutions,
 *  its comments with their replies, anchors and resolutions, its messages, and its check results.
 *  Closed placeholders fill unscoped keys below the issue. Children, files, images, and comments
 *  or asks on other documents are left out and counted.
 *
 *  What it never copies, each checked before the write: an issue of a project that the scope's
 *  `public_projects` does not name (the run stops, and nothing of the issue is read), a deleted or
 *  author-visible item, and any write whose body or actor holds a credential's shape.
 *
 *  Who wrote what, in the preview: a person writes as that person, by the preview's dev sign-in;
 *  an agent writes as its own session over the harness's agent bearer, `e2e-token`
 *  (e2e/run-server.sh), a test token of the public repository. The last line is
 *  `PREVIEW-COPIED <json>`: per issue, what was copied, what was left out and what was refused. */
import { parseArgs } from "node:util";
import type { Result } from "../../web/src/api/paths";
import type { Actor } from "../../web/src/api/types";
import { compareTimestamps } from "../../web/src/lib/timestamps";

type Scope = { public_projects: string[]; issues: string[] };
/** A writer as e2e/api.ts's calls take one: a person by dev sign-in, a session by the bearer. */
type Writer = { login: string } | { as: "agent"; actor: Actor };

/** The row type of a list read whose document also allows a page or a single row: the read the
 *  copy makes (no `limit`, no `id`) answers the whole list. */
type Row<T> = Extract<T, readonly unknown[]>[number];
type Issue = Result<"/api/v1/issues/{key}", "get">;
type Comment = Row<Result<"/api/v1/issues/{key}/comments", "get">>;
type Ask = Row<Result<"/api/v1/issues/{key}/asks", "get">>;
type Artifact = Result<"/api/v1/issues/{key}/artifacts", "get">[number];
type Thread = Row<Result<"/api/v1/issues/{key}/messages", "get">>;
type Checks = Result<"/api/v1/issues/{key}/results", "get">;
type Blocks = Result<"/api/v1/artifacts/{id}/blocks", "get">;
type DocumentText = Result<"/api/v1/issues/{key}/artifacts/{slug}/text", "get">;
type Projects = Result<"/api/v1/projects", "get">;
type HistoricalDecision =
  | { answer: Pick<NonNullable<Ask["answer"]>, "act" | "at" | "selected" | "text" | "user"> }
  | {
      resolution: Pick<
        NonNullable<Ask["resolution"]>,
        "actor" | "at" | "dispatch_words" | "kind" | "reason"
      >;
    };

const LOADER: Writer = {
  actor: {
    id: "preview-copy",
    kind: "session",
    origin: { session_title: "Preview copy (INFRA-6968)" },
  },
  as: "agent",
};
/** The person the copy writes as where a write needs a person: a project, a P0 priority. */
const PERSON: Writer = { login: "preview-copy" };
const PLACEHOLDER_TITLE = "Not in this copy: the preview copies only the issues its scope names";
/** The credential shapes packages/envoy/infra/scripts/operator-token-minters.sh refuses
 *  (Dispatch's own `dsp_` token among them), with Tailscale keys and private keys, each held to a
 *  left boundary so that a slug such as `task-…` is no `sk-` key. */
const CREDENTIAL =
  /(?<![A-Za-z0-9])(?:(?:gh[pousr]_|github_pat_)[A-Za-z0-9._-]{20,}|(?:sk-|dsp_|ddsat_|ddpat_|ddapp_|ya29\.|xox[a-z]-|glpat-|npm_)[A-Za-z0-9_-]{20,}|AIza[A-Za-z0-9_-]{35,}|(?:AKIA|ASIA)[A-Z0-9]{16}(?![A-Za-z0-9])|tskey-[a-z]+-[A-Za-z0-9-]{10,})|-----BEGIN [A-Z ]*PRIVATE KEY-----/;

class ScopeRefused extends Error {}

const { values } = parseArgs({
  options: { preview: { type: "string" }, scope: { type: "string" } },
});
if (!values.scope || !values.preview)
  throw new Error("usage: bun preview-copy.ts --scope <scope.json> --preview <address>");
const scope: Scope = await Bun.file(values.scope).json();
// e2e/api.ts reads its server from PLAYWRIGHT_BASE_URL when it is first imported, so it is
// imported only once that names the preview (local-instance.ts imports it after the harness
// starts for the same reason).
process.env.PLAYWRIGHT_BASE_URL = new URL(values.preview).origin;
// A deployed run's E2E_AGENT_TOKEN would replace the harness's `e2e-token` in e2e/api.ts.
delete process.env.E2E_AGENT_TOKEN;
const api = await import("../api");

const keyRule = /^([A-Z][A-Z0-9]{1,9})-([1-9][0-9]*)$/;
/** An issue key's project and number, or a refusal naming it. */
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

/** The project of each scoped key, refused before any read when the scope does not name it public. */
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

// ---------- production: GET only ----------
async function prod<T>(path: string): Promise<T> {
  // A read that names an issue names one of a public project: the reader itself refuses any other.
  const named = /^issues\/([A-Z][A-Z0-9]*)-[0-9]+/.exec(path);
  if (named && !scope.public_projects.includes(named[1]))
    throw new ScopeRefused(`a read of ${path} names project ${named[1]}`);
  const child = Bun.spawn(["dispatch", "api", "--path", `/api/v1/${path}`], {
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

/** The writer a production actor becomes: a person signs in as that person, a session writes as
 *  itself over the agent bearer, and any other actor writes as the copy. */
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

// ---------- what each issue copied, left out and refused ----------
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

/** Whether `item` may be copied: not withdrawn and not author-visible. Not every kind's document
 *  names both fields (an ask carries neither), so each is read where present. */
function admitted(key: string, kind: string, item: object): boolean {
  const { deleted_at, visibility } = item as { deleted_at?: string | null; visibility?: string };
  if (deleted_at) count(tally(key).left_out, `${kind}: deleted`);
  else if (visibility === "author") count(tally(key).left_out, `${kind}: author visibility`);
  else return true;
  return false;
}

/** Every write of the copy: `send(body, writer)`, unless a string anywhere in the body or its
 *  actor holds a credential's shape, which is counted as `<kind>: credential shape` and sent
 *  nowhere. The walk reads every value of the write, so no field can skip the check, and it tests
 *  each string as written: JSON's escapes would put a letter (`\n`, `\t`) before a key that starts
 *  a line, and the pattern's left boundary would then miss it. */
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

/** A refusal's status and code alone: the rest of the answer can quote what was written. */
function said(error: unknown): string {
  if (error instanceof api.ApiError) return `${error.status} ${error.code}`.trim();
  return error instanceof Error ? error.message : String(error);
}

// The hook authenticates the harness bearer but takes the recorded actor inside the decision.
async function importDecision(id: string, body: HistoricalDecision): Promise<true> {
  const response = await fetch(
    `${api.baseUrl}/api/v1/asks/${encodeURIComponent(id)}/_test/decision-history`,
    {
      body: JSON.stringify(body),
      headers: {
        Authorization: `Bearer ${api.e2eAgentToken}`,
        "Content-Type": "application/json",
      },
      method: "POST",
      redirect: "error",
    }
  );
  await response.body?.cancel();
  if (response.status !== 204)
    throw new Error(`historical decision import returned HTTP ${response.status}`);
  return true;
}

// ---------- ids: production -> copy ----------
const ids = new Map<string, string>();
const itemRef =
  /dispatch:\/\/([A-Z][A-Z0-9]*-[0-9]+)\/(comment|ask|message)\/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})/g;
/** `text` with each reference to a comment, ask or message the copy holds pointed at the copy's. */
const rewrite = (text: string) =>
  text.replace(itemRef, (whole, key, kind, id) =>
    ids.has(id) ? `dispatch://${key}/${kind}/${ids.get(id)}` : whole
  );

// ---------- the project and the keys ----------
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

/** Placeholders below `number`, closed, so the next issue made is `<project>-<number>`. */
async function fillTo(project: string, number: number): Promise<void> {
  const next = await nextNumber(project);
  if (next > number)
    throw new Error(
      `${project}-${number} exists in the preview: copy each issue once, into a fresh preview`
    );
  const queue = Array.from({ length: number - next }, (_, i) => next + i);
  const worker = async () => {
    for (let n = queue.shift(); n !== undefined; n = queue.shift()) {
      // `force`: the duplicate check refuses a title like one the project holds, which each is.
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

// ---------- one issue ----------
/** The anchor of a copied comment on the copy's document, or undefined where production's newest
 *  text no longer holds its quote: production shows such a comment as orphaned, and the copy
 *  keeps it as a comment of the issue. */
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
  // The quote stands more than once: the occurrence on a line of the anchored block's kind.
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

async function copyIssue(key: string): Promise<void> {
  const t = tally(key);
  const issue = await prod<Issue>(`issues/${key}`);
  const [comments, asks, artifacts, threads] = await Promise.all([
    prod<Comment[]>(`issues/${key}/comments`),
    prod<Ask[]>(`issues/${key}/asks?thread=1`),
    prod<Artifact[]>(`issues/${key}/artifacts`),
    prod<Thread[]>(`issues/${key}/messages`),
  ]);
  const checks: NonNullable<Checks["checks"]> = issue.verification_artifact_id
    ? ((await prod<Checks>(`issues/${key}/results`)).checks ?? [])
    : [];
  // The spec and the Verification document; every other document, file and image is left out.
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

  // The issue, at its key.
  const { project, number } = keyParts(key);
  await ensureProject(project);
  await fillTo(project, number);
  const priority = issue.priority ?? null;
  // A P0 create needs the p0 scope, which no session holds: a person sets P0 after the create.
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

  // An ask opened by a block that the document's newest text still holds: the copy's upload opens it.
  const inBlock = (ask: Ask) =>
    Boolean(ask.block_id) &&
    copied.has(ask.block_artifact?.id ?? "") &&
    (texts.get(ask.block_artifact?.id ?? "") ?? "").includes(`{#${ask.block_id}`);
  for (const doc of documents) {
    const writer = writerOf(doc.versions?.at(-1)?.authors?.[0] ?? doc.created_by);
    at(doc.created_at, `document ${doc.slug}`, async () => {
      if (!admitted(key, "document", doc)) return;
      // spec.md exists from the issue's create: this upload is its next version, named by its token.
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
      // The document settles after its write answers, so its block asks appear a moment later.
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
      continue;
    }
    if (!admitted(key, "ask", ask)) {
      skipped.add(ask.id);
      continue;
    }
    if (!inBlock(ask)) {
      at(ask.created_at, `ask ${ask.id.slice(0, 8)}`, async () => {
        const writer = writerOf(ask.author);
        let opened: string | undefined;
        if (ask.kind === "approval") {
          const document = copyOf.get(ask.approval?.artifact_id ?? "")?.id;
          if (document === undefined) throw new Error("the approval's document is not in the copy");
          const summary = ask.question.replace(/^Approve [\s\S]*?\? /, "");
          const request = {
            include_verification: (ask.approval?.documents?.length ?? 1) > 1,
            summary: summary === ask.question ? null : summary,
          };
          const requested = await written(key, "ask", request, writer, (b, w) =>
            api.requestApproval(document, b, w)
          );
          // A request for a version the copy already holds approved opens no ask.
          opened = requested?.ask?.id;
        } else {
          const question = {
            kind: ask.kind,
            multiple: ask.multiple,
            options: (ask.options ?? []).map((option) => ({
              description: option.description ?? "",
              label: option.label,
            })),
            question: rewrite(ask.question),
            urgency: ask.urgency,
          };
          const document = ask.artifact_id ? copyOf.get(ask.artifact_id)?.id : undefined;
          if (ask.artifact_id && document === undefined)
            throw new Error("its document is not in the copy");
          const row = await written(key, "ask", question, writer, (b, w) =>
            document === undefined
              ? api.createAsk(key, b, w)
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
    const history = ask.thread?.answers ?? [];
    for (const answer of history.length > 0 ? history : ask.answer ? [ask.answer] : []) {
      at(answer.at, `answer ${ask.id.slice(0, 8)}`, async () => {
        if (skipped.has(ask.id)) return;
        const copy = ids.get(ask.id);
        if (copy === undefined) throw new Error("the ask is not in the copy");
        const body = {
          answer: {
            act: answer.act,
            at: answer.at,
            selected: answer.selected ?? [],
            text: typeof answer.text === "string" ? rewrite(answer.text) : null,
            user: answer.user,
          },
        };
        const sent = await written(key, "answer", body, LOADER, (b) => importDecision(copy, b));
        if (sent !== undefined) count(t.copied, "answer");
      });
    }
    if (ask.resolution) {
      const resolution = ask.resolution;
      at(resolution.at, `resolve ${ask.id.slice(0, 8)}`, async () => {
        if (skipped.has(ask.id)) return;
        const copy = ids.get(ask.id);
        if (copy === undefined) throw new Error("the ask is not in the copy");
        const sent =
          resolution.kind === "declined"
            ? await written(
                key,
                "resolution",
                {
                  resolution: {
                    actor: resolution.actor,
                    at: resolution.at,
                    dispatch_words: resolution.dispatch_words,
                    kind: resolution.kind,
                    reason: rewrite(resolution.reason ?? ""),
                  },
                },
                LOADER,
                (b) => importDecision(copy, b)
              )
            : await written(
                key,
                "resolution",
                {
                  kind: resolution.kind === "withdrawn" ? "retracted" : resolution.kind,
                  reason: rewrite(resolution.reason ?? ""),
                },
                writerOf(resolution.actor),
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
        if (copy === undefined) return;
        await written(key, "comment resolution", {}, writerOf(comment.resolved_by), (_, w) =>
          api.resolveComment(copy, w)
        );
      });
    }
  }

  for (const thread of threads) {
    for (const message of [thread.message, ...(thread.replies ?? [])]) {
      at(message.created_at, `message ${message.id.slice(0, 8)}`, async () => {
        if (skipped.has(message.in_reply_to ?? "") || !admitted(key, "message", message)) {
          skipped.add(message.id);
          return;
        }
        const inReplyTo = message.in_reply_to ? ids.get(message.in_reply_to) : undefined;
        if (message.in_reply_to && !inReplyTo)
          throw new Error("the message it answers is not in the copy");
        // A root sent to an agent goes with the delivery mode production recorded for it.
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

  // Each result recorded by this issue on its own checks, naming the check by its block reference.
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

  events.sort((a, b) => compareTimestamps(a.at, b.at) || a.order - b.order);
  for (const event of events) {
    try {
      await event.run();
    } catch (error) {
      t.refused.push(`${event.what} (${event.at}): ${said(error)}`);
    }
  }
  // The parent, where the scope copies it too: written last, so the issue's own spec is written
  // while it is no child (a child's spec is refused a requirement its ancestor holds).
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

// ---------- main ----------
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
