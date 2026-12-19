/** Copies production issues into a running preview (README.md, "Copy"), through the routes a
 *  person or an agent writes through, never by SQL:
 *
 *    bun preview-copy.ts --scope scope.json --preview https://<the preview's tailnet name>/
 *
 *  Production is read with GETs alone, by `dispatch api`, which carries the caller's own
 *  credential; this program reads no token and sends none to the preview. What it copies, for each
 *  issue of the scope, in the order production wrote it: the issue at its own key (the keys below
 *  it that the scope does not name are "Not in this copy" placeholders, closed), its spec and its
 *  Verification document at their newest text, its asks with their answers and resolutions, its
 *  comments with their replies, anchors and resolutions, its messages, and the results recorded on
 *  its checks. A comment or an ask on any other document, a child, a file and an image are left
 *  out and counted.
 *
 *  What it never copies, each checked before the first write: an issue of a project that the
 *  scope's `public_projects` does not name (the run stops, and nothing of the issue is read), an
 *  item whose visibility is `author`, and an item whose text holds a credential's shape.
 *
 *  Who wrote what, in the preview: a person writes as that person, by the preview's dev sign-in;
 *  an agent writes as its own session over the harness's agent bearer `e2e-token`
 *  (e2e/run-server.sh), a test token of the public repository. The last line is
 *  `PREVIEW-COPIED <json>`: per issue, what was copied, what was left out and what was refused. */
import { parseArgs } from "node:util";

// biome-ignore lint/suspicious/noExplicitAny: production's answers are read field by field.
type Json = any;
type Actor = { kind: "user" | "session"; id: string; origin?: Record<string, string> };
type Scope = { public_projects: string[]; issues: string[] };

const PREVIEW_AGENT_TOKEN = "e2e-token";
const LOADER: Actor = {
  id: "preview-copy",
  kind: "session",
  origin: { session_title: "Preview copy (INFRA-6968)" },
};
/** The person the copy writes as where a write needs a person: a project, a P0 priority. */
const PERSON: Actor = { id: "preview-copy", kind: "user" };
const PLACEHOLDER_TITLE = "Not in this copy: the preview copies only the issues its scope names";
/** The shapes of the credentials Dispatch's own texts have been seen to quote, and of keys whose
 *  shape names them: a text holding one is not written. */
const CREDENTIAL =
  /tskey-[a-z]+-[A-Za-z0-9-]{10,}|gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}|sk-(ant-|proj-)?[A-Za-z0-9_-]{30,}|AKIA[0-9A-Z]{16}|xox[abposr]-[A-Za-z0-9-]{10,}|-----BEGIN [A-Z ]*PRIVATE KEY-----/;

class ScopeRefused extends Error {}

const { values } = parseArgs({
  options: { preview: { type: "string" }, scope: { type: "string" } },
});
if (!values.scope || !values.preview)
  throw new Error("usage: bun preview-copy.ts --scope <scope.json> --preview <address>");
const scope: Scope = await Bun.file(values.scope).json();
const base = new URL(values.preview);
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
async function prod(path: string): Promise<Json> {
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
  return JSON.parse(text);
}

// ---------- the preview ----------
const cookies = new Map<string, string>();
async function cookieOf(login: string): Promise<string> {
  const known = cookies.get(login);
  if (known !== undefined) return known;
  const url = new URL("/auth/_dev/signin", base);
  url.searchParams.set("login", login);
  url.searchParams.set("next", "/");
  const response = await fetch(url, { redirect: "manual" });
  const cookie = response.headers
    .getSetCookie()
    .map((line) => line.split(";")[0])
    .find((pair) => pair.startsWith("dsession="));
  if (response.status !== 302 || cookie === undefined)
    throw new Error(`dev sign-in of ${login}: ${response.status} ${await response.text()}`);
  cookies.set(login, cookie);
  return cookie;
}

/** The writer a production actor becomes: a person signs in as that person, a session writes as
 *  itself over the agent bearer, and any other actor writes as the copy. */
function writerOf(actor: Json): Actor {
  if (actor?.kind === "user" && typeof actor.id === "string") return { id: actor.id, kind: "user" };
  if (actor?.kind === "session" && typeof actor.id === "string") {
    const origin = Object.fromEntries(
      Object.entries(actor.origin ?? {}).filter(
        ([, value]) => typeof value === "string" && value !== ""
      )
    ) as Record<string, string>;
    return { id: actor.id, kind: "session", origin };
  }
  return LOADER;
}

/** A write the preview refused: its status, code and words, never the rest of the answer. */
class Refused extends Error {
  readonly code: string;
  constructor(
    readonly status: number,
    body: string,
    what: string
  ) {
    let code = "";
    let said = "(no JSON answer)";
    try {
      const parsed = JSON.parse(body);
      code = typeof parsed.code === "string" ? parsed.code : "";
      said = `${code} ${String(parsed.error ?? "").slice(0, 200)}`;
    } catch {}
    super(`${what}: ${status} ${said.trim()}`);
    this.code = code;
  }
}

async function call(writer: Actor, method: string, path: string, body?: object): Promise<Json> {
  const headers: Record<string, string> = { "Content-Type": "application/json" };
  if (writer.kind === "user")
    Object.assign(headers, { Cookie: await cookieOf(writer.id), Origin: base.origin });
  else headers.Authorization = `Bearer ${PREVIEW_AGENT_TOKEN}`;
  const payload =
    body === undefined || writer.kind === "user" || method === "GET"
      ? body
      : { ...body, actor: writer };
  const response = await fetch(new URL(`/api/v1/${path}`, base), {
    body: payload === undefined ? undefined : JSON.stringify(payload),
    headers,
    method,
  });
  const text = await response.text();
  if (!response.ok) throw new Refused(response.status, text, `${method} ${path}`);
  return text === "" ? undefined : JSON.parse(text);
}
const read = (path: string) => call(LOADER, "GET", path);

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

/** Whether `item` may be copied: not withdrawn, not author-visible, and no credential's shape in
 *  `texts`. */
function admitted(
  key: string,
  kind: string,
  item: Json,
  ...texts: (string | null | undefined)[]
): boolean {
  if (item?.deleted_at) count(tally(key).left_out, `${kind}: deleted`);
  else if (item?.visibility === "author") count(tally(key).left_out, `${kind}: author visibility`);
  else if (texts.some((text) => typeof text === "string" && CREDENTIAL.test(text)))
    count(tally(key).left_out, `${kind}: credential shape`);
  else return true;
  return false;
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
  const held: Json = await read("projects");
  if ((Array.isArray(held) ? held : held.projects).some((row: Json) => row.key === project)) return;
  const source: Json = await prod("projects");
  const row = (Array.isArray(source) ? source : source.projects).find(
    (p: Json) => p.key === project
  );
  await call(PERSON, "POST", "projects", {
    default_assignee: PERSON.id,
    key: project,
    name: row?.name ?? project,
  });
  log("project", { project });
}

async function nextNumber(project: string): Promise<number> {
  return Number((await read(`issues?project=${project}&limit=1`)).total) + 1;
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
      const made = await call(LOADER, "POST", "issues", {
        force: true,
        project,
        title: PLACEHOLDER_TITLE,
      });
      await call(LOADER, "PATCH", `issues/${made.key}`, { assignee: null, status: "done" });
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
  source: Json,
  slug: string,
  key: string
): Promise<Json> {
  const quote: unknown = source.anchor?.quote;
  if (typeof quote !== "string" || quote === "")
    throw new Error("the comment's anchor holds no quote");
  const markdown: string = (await read(`issues/${key}/artifacts/${slug}/text`)).markdown ?? "";
  const places: number[] = [];
  for (let at = markdown.indexOf(quote); at !== -1; at = markdown.indexOf(quote, at + 1))
    places.push(at);
  if (places.length === 0) return undefined;
  if (places.length === 1) return { artifact: copyDocument, quote };
  // The quote stands more than once: the occurrence on a line of the anchored block's kind.
  const blocks: Json = await prod(`artifacts/${source.anchor.artifact_id}/blocks`);
  const kind = (Array.isArray(blocks) ? blocks : (blocks.blocks ?? [])).find(
    (block: Json) => block.id === source.anchor.block_id
  )?.type;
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
  const issue: Json = await prod(`issues/${key}`);
  const [comments, asks, artifacts, threads]: Json[][] = await Promise.all([
    prod(`issues/${key}/comments`),
    prod(`issues/${key}/asks?thread=1`),
    prod(`issues/${key}/artifacts`),
    prod(`issues/${key}/messages`),
  ]);
  const results: Json = issue.verification_artifact_id
    ? await prod(`issues/${key}/results`)
    : { checks: [] };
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
    texts.set(doc.id, (await prod(`issues/${key}/artifacts/${doc.slug}/text`)).markdown);
  const copied = new Set(documents.map((doc) => doc.id));

  // The issue, at its key.
  const { project, number } = keyParts(key);
  await ensureProject(project);
  await fillTo(project, number);
  const maker = writerOf(issue.created_by);
  const priority: number | null = issue.priority ?? null;
  // A P0 create needs the p0 scope, which no session holds: a person sets P0 after the create.
  const made = await call(maker, "POST", "issues", {
    force: true,
    priority: priority === null ? undefined : Math.max(priority, 1),
    project,
    title: issue.title,
  });
  if (made.key !== key) throw new Error(`made ${made.key}, not ${key}`);
  if (priority === 0) await call(PERSON, "PATCH", `issues/${key}`, { priority: 0 });
  count(t.copied, "issue");

  type Event = { at: string; order: number; what: string; run: () => Promise<void> };
  const events: Event[] = [];
  const at = (when: string, what: string, run: () => Promise<void>) =>
    events.push({ at: when, order: events.length, run, what });
  const copyOf = new Map<string, { id: string; slug: string }>();
  const skipped = new Set<string>();

  // An ask opened by a block that the document's newest text still holds: the copy's upload opens it.
  const inBlock = (ask: Json) =>
    Boolean(ask.block_id) &&
    copied.has(ask.block_artifact?.id) &&
    (texts.get(ask.block_artifact.id) ?? "").includes(`{#${ask.block_id}`);
  for (const doc of documents) {
    const writer = writerOf(doc.versions?.at(-1)?.authors?.[0] ?? doc.created_by);
    at(doc.created_at, `document ${doc.slug}`, async () => {
      const markdown = texts.get(doc.id) ?? "";
      if (!admitted(key, "document", doc, markdown)) return;
      // spec.md exists from the issue's create: this upload is its next version, named by its token.
      const held: Json[] = await read(`issues/${key}/artifacts`);
      const same = held.find((a) => a.name === doc.name);
      const token =
        same === undefined
          ? undefined
          : (await read(`issues/${key}/artifacts/${same.slug}/text`)).token;
      const uploaded = (
        await call(writer, "POST", `issues/${key}/artifacts`, {
          content: markdown,
          name: doc.name,
          ...(token ? { precondition: { document: token } } : {}),
        })
      ).artifact;
      copyOf.set(doc.id, { id: uploaded.id, slug: uploaded.slug });
      count(t.copied, "document");
      const opened = asks.filter((ask) => inBlock(ask) && ask.block_artifact.id === doc.id);
      // The document settles after its write answers, so its block asks appear a moment later.
      for (const deadline = Date.now() + 30_000; opened.length > 0; ) {
        const now: Json[] = await read(`issues/${key}/asks`);
        const byBlock = new Map(
          now
            .filter((ask) => ask.block_artifact?.id === uploaded.id)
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
    if ((on && !copied.has(on)) || !admitted(key, "ask", ask, ask.question)) {
      if (on && !copied.has(on)) count(t.left_out, "ask on a document not copied");
      skipped.add(ask.id);
      continue;
    }
    if (!inBlock(ask)) {
      at(ask.created_at, `ask ${ask.id.slice(0, 8)}`, async () => {
        let opened: Json;
        if (ask.kind === "approval") {
          const document = copyOf.get(ask.approval.artifact_id)?.id;
          if (document === undefined) throw new Error("the approval's document is not in the copy");
          const summary = ask.question.replace(/^Approve [\s\S]*?\? /, "");
          opened = await call(
            writerOf(ask.author),
            "POST",
            `artifacts/${document}/approval-requests`,
            {
              include_verification: (ask.approval?.documents?.length ?? 1) > 1,
              summary: summary === ask.question ? null : summary,
            }
          );
          // A request for a version the copy already holds approved opens no ask.
          if (opened && "ask" in opened && opened.ask === null) {
            skipped.add(ask.id);
            return;
          }
          opened = opened.ask ?? opened;
        } else {
          const where = ask.artifact_id
            ? `artifacts/${copyOf.get(ask.artifact_id)?.id}/asks`
            : `issues/${key}/asks`;
          opened = await call(writerOf(ask.author), "POST", where, {
            kind: ask.kind,
            multiple: ask.multiple,
            options: (ask.options ?? []).map((option: Json) => ({
              description: option.description ?? "",
              label: option.label,
            })),
            question: rewrite(ask.question),
            urgency: ask.urgency,
          });
        }
        ids.set(ask.id, opened.ask?.id ?? opened.id);
        count(t.copied, "ask");
      });
    }
    for (const answer of ask.thread?.answers ?? []) {
      at(answer.at, `answer ${ask.id.slice(0, 8)}`, async () => {
        if (skipped.has(ask.id)) return;
        const copy = ids.get(ask.id);
        if (copy === undefined) throw new Error("the ask is not in the copy");
        if (!admitted(key, "answer", answer, answer.text)) return;
        // A document version that settles after the ask was read moves the ask (409 ASK_EDITED):
        // the answer is sent again against the ask as it then reads.
        for (let attempt = 1; ; attempt++) {
          const now: Json = (await read(`asks/${copy}`)).ask;
          try {
            await call({ id: answer.user, kind: "user" }, "POST", `asks/${copy}/answer`, {
              expected_answer_at: now.answer?.at ?? null,
              expected_edited_at: now.edited_at ?? null,
              selected: answer.selected ?? [],
              text: typeof answer.text === "string" ? rewrite(answer.text) : null,
            });
            break;
          } catch (error) {
            if (!(error instanceof Refused) || error.code !== "ASK_EDITED" || attempt === 3)
              throw error;
            await Bun.sleep(500 * attempt);
          }
        }
        count(t.copied, "answer");
      });
    }
    if (ask.resolution) {
      const resolution = ask.resolution;
      at(resolution.at, `resolve ${ask.id.slice(0, 8)}`, async () => {
        if (skipped.has(ask.id)) return;
        const copy = ids.get(ask.id);
        if (copy === undefined) throw new Error("the ask is not in the copy");
        if (resolution.kind === "declined")
          await call(writerOf(resolution.actor), "POST", `asks/${copy}/decline`, {
            note: resolution.reason ?? "",
          });
        else
          await call(writerOf(resolution.actor), "POST", `asks/${copy}/resolve`, {
            kind: resolution.kind === "withdrawn" ? "retracted" : resolution.kind,
            reason: rewrite(resolution.reason ?? ""),
          });
        count(t.copied, "resolution");
      });
    }
  }

  for (const comment of comments) {
    const anchored = comment.artifact_id ?? comment.anchor?.artifact_id;
    at(comment.created_at, `comment ${comment.id.slice(0, 8)}`, async () => {
      if (
        (anchored && !copied.has(anchored)) ||
        skipped.has(comment.reply_to) ||
        skipped.has(comment.ask_id)
      ) {
        count(
          t.left_out,
          anchored && !copied.has(anchored)
            ? "comment on a document not copied"
            : "comment under an item not copied"
        );
        skipped.add(comment.id);
        return;
      }
      if (!admitted(key, "comment", comment, comment.body)) {
        skipped.add(comment.id);
        return;
      }
      const body: Json = { body: rewrite(comment.body) };
      if (comment.reply_to) body.reply_to = ids.get(comment.reply_to);
      if (comment.ask_id) body.ask_id = ids.get(comment.ask_id);
      if (comment.turn) body.turn = comment.turn;
      if ((comment.reply_to && !body.reply_to) || (comment.ask_id && !body.ask_id))
        throw new Error("the comment it answers, or its ask, is not in the copy");
      if (anchored) {
        const document = copyOf.get(anchored);
        if (document === undefined) throw new Error("its document is not in the copy");
        body.anchor = await anchorOn(document.id, comment, document.slug, key);
        if (body.anchor === undefined)
          count(t.left_out, "comment anchor: quote gone from the newest text");
      }
      ids.set(
        comment.id,
        (await call(writerOf(comment.author), "POST", `issues/${key}/comments`, body)).id
      );
      count(t.copied, "comment");
    });
    if (comment.resolved && comment.resolved_at) {
      at(comment.resolved_at, `resolve comment ${comment.id.slice(0, 8)}`, async () => {
        const copy = ids.get(comment.id);
        if (copy === undefined) return;
        await call(writerOf(comment.resolved_by), "POST", `comments/${copy}/resolve`, {});
      });
    }
  }

  for (const thread of threads) {
    for (const message of [thread.message, ...(thread.replies ?? [])]) {
      at(message.created_at, `message ${message.id.slice(0, 8)}`, async () => {
        if (skipped.has(message.in_reply_to) || !admitted(key, "message", message, message.body)) {
          skipped.add(message.id);
          return;
        }
        const body: Json = { body: rewrite(message.body) };
        if (message.in_reply_to) {
          body.in_reply_to = ids.get(message.in_reply_to);
          if (!body.in_reply_to) throw new Error("the message it answers is not in the copy");
        } else if (message.target) {
          // A root sent to an agent goes with the delivery mode production recorded for it.
          const delivery = message.deliveries?.[0]?.delivery;
          if (typeof delivery !== "string" || delivery === "")
            throw new Error(`its root targets ${message.target} with no recorded delivery mode`);
          Object.assign(body, { delivery, target: message.target });
        }
        const sent = await call(writerOf(message.author), "POST", `issues/${key}/messages`, body);
        ids.set(message.id, (sent.message ?? sent).id);
        count(t.copied, "message");
      });
    }
  }

  // Each result recorded by this issue on its own checks, naming the check by its block reference.
  for (const check of results.checks) {
    for (const result of check.results) {
      if (result.check_issue_key !== key || result.issue_key !== key) {
        count(t.left_out, "result recorded by or on another issue");
        continue;
      }
      at(result.created_at, `result ${check.block_id}`, async () => {
        const document = copyOf.get(result.check_artifact_id);
        if (document === undefined) throw new Error("its Verification document is not in the copy");
        if (!admitted(key, "result", result, result.observed, result.run, result.surface)) return;
        const body: Json = {
          check: `dispatch://${key}/artifact/${document.slug}#b-${result.check_block_id}`,
          commit: result.commit_sha,
          role: result.role,
          verdict: result.verdict,
        };
        for (const name of [
          "surface",
          "run",
          "observed",
          "negative_control",
          "failed",
          "skipped",
          "excluded",
        ]) {
          if (result[name] !== null && result[name] !== undefined && result[name] !== "")
            body[name] = result[name];
        }
        await call(writerOf(result.actor), "POST", `issues/${key}/results`, body);
        count(t.copied, "result");
      });
    }
  }

  events.sort((a, b) => (a.at === b.at ? a.order - b.order : a.at < b.at ? -1 : 1));
  for (const event of events) {
    try {
      await event.run();
    } catch (error) {
      t.refused.push(
        `${event.what} (${event.at}): ${error instanceof Error ? error.message : String(error)}`
      );
    }
  }
  // The parent, where the scope copies it too: written last, so the issue's own spec is written
  // while it is no child (a child's spec is refused a requirement its ancestor holds).
  if (issue.parent && scope.issues.includes(issue.parent)) {
    await call(PERSON, "PATCH", `issues/${key}`, { parent: issue.parent }).catch((error) =>
      t.refused.push(`parent ${issue.parent}: ${error}`)
    );
  }
  if (issue.status && issue.status !== "triage") {
    await call(PERSON, "PATCH", `issues/${key}`, { status: issue.status }).catch((error) =>
      t.refused.push(`status ${issue.status}: ${error}`)
    );
  }
  log("issue", { key, ...t, refused: t.refused.length });
}

// ---------- main ----------
try {
  checkScope();
  const order = [...scope.issues].sort((a, b) => keyParts(a).number - keyParts(b).number);
  for (const key of order) await copyIssue(key);
  console.log(
    `PREVIEW-COPIED ${JSON.stringify({ preview: base.origin, issues: Object.fromEntries(tallies) })}`
  );
} catch (error) {
  console.error(`PREVIEW-COPY-REFUSED ${error instanceof Error ? error.message : String(error)}`);
  process.exit(error instanceof ScopeRefused ? 2 : 1);
}
