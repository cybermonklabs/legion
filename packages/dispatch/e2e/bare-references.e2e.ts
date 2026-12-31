/** @stack real opens the spec's live editor and its margin for every assertion */
import { readFileSync, statfsSync } from "node:fs";
import { dirname, join } from "node:path";
import { createInterface } from "node:readline";

import { DISPATCH_TEXT_REFERENCES, isIdPrefix } from "@legion/contracts";

import {
  answerAsk,
  baseUrl,
  createAsk,
  createComment,
  createIssueArtifact,
  dashboardOrigin,
  editComment,
  getArtifactText,
  listMyAnswers,
  userHeaders,
} from "./api";
import { seedDecisionBody } from "./decision-bodies";
import { connectedDot, documentEditor, openSpec } from "./editor";
import { DONE, inboxList, inboxRow } from "./inbox-pane";
import { loadedDoneIds } from "./inbox-window";
import { spawnPsql, sql } from "./psql";
import {
  ANCHOR,
  ANSWER_PREVIEW,
  answeredQuestionPreview,
  expectIssueReference,
  FOUND_REFERENCE,
  HOST_KEY,
  issueReferenceName,
  type NamedIssue,
  OTHER_KEY,
  openMarginThread,
  QUESTION_IDS,
  questionBlock,
  questionText,
  RENDERED_BODY,
  type ReferenceWorld,
  referenceAgent,
  type SettledQuestion,
  seedReferenceWorld,
  settledQuestions,
} from "./reference-surfaces";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

type Row = (typeof DISPATCH_TEXT_REFERENCES)[number];

const TABLE_ORIGIN = "https://dispatch.test";

const NO_ISSUE_ROW = "Blocked on CORE-1, which no issue holds.";
const NO_ISSUE_KEY = "CORE-404";

const DECISION_BLOCK_ROW = ":::ask{#q2}\nWhich region first?\n:::";

const NESTED_PAST_THE_BOUND =
  "it nests blocks past the bound the server holds a document to, so the upload of every row would be refused whole";

const BEHIND_A_BYTE_ORDER_MARK =
  "it starts with a byte order mark, which a reader drops only at the start of a whole text: written after the rows above it, the mark is its line's text, so the row reads otherwise there";

const EDITOR_EXCLUDED: Readonly<Record<string, string>> = {
  "```\ndispatch://CORE-1":
    "an unclosed fence, which in a document opens a block that swallows every row written after it",
  "```a`b\ndispatch://CORE-1\n```":
    "a backtick in a fence's info string: the two readers of a reference follow CommonMark, which takes this for no fence at all, and the document editor's own parser does not - it opens a block here and swallows every row after it. So a party written on that line is delivered while a reader of the document sees code, which is the milder of the two directions and is left as it stands: aligning the readers would make them wrong against the server's renderer and every other reader of the stored text, and aligning the editor means changing vendored parsing for every document",
  ':::callout{#d1 affects="dispatch://CORE-1/spec#b-a dispatch://CORE-1/spec#b-b"}':
    "an unclosed directive, which in a document opens a block that swallows the text after it",
  [DECISION_BLOCK_ROW]:
    "written into a document it is the q2 question block's own declaration, not text in it",
  "See &#35;q2 here.":
    "a document stores no numeric character reference: the parse reads it as the text `See #q2 here.`",
  "See \\#q2 and #q3 here.":
    "a document stores no backslash escape: the parse reads it as the text `See #q2 and #q3 here.`",
  [`${"- ".repeat(51)}    dispatch://role/reviewer\n`]: NESTED_PAST_THE_BOUND,
  [`${"> ".repeat(100)}>     dispatch://role/reviewer\n`]: NESTED_PAST_THE_BOUND,
  "\uFEFFCORE-1 is next, then #q2.": BEHIND_A_BYTE_ORDER_MARK,
  "\uFEFF#q2 first, then CORE-1.": BEHIND_A_BYTE_ORDER_MARK,
  "\uFEFF\uFEFFCORE-1 is next, then #q2.": BEHIND_A_BYTE_ORDER_MARK,
  "\uFEFF\uFEFF#q2 first, then CORE-1.": BEHIND_A_BYTE_ORDER_MARK,
  "\uFEFF```\ndispatch://role/reviewer\n```\n": BEHIND_A_BYTE_ORDER_MARK,
  "\uFEFF\uFEFF```\ndispatch://role/reviewer\n```\n": BEHIND_A_BYTE_ORDER_MARK,
};

function writesAnAmbiguousPrefix(row: Row): boolean {
  const ids = Object.keys(row.items ?? {});
  return ids.some((id, at) =>
    ids.some((other, index) => index > at && other.slice(0, 8) === id.slice(0, 8))
  );
}

interface Case {
  readonly index: number;
  readonly row: Row;
  readonly body: string;
  readonly links: readonly string[];
  readonly drawn: readonly string[];
}

function rowName(item: Case): string {
  return `row ${item.index} ${JSON.stringify(item.row.body)}`;
}

function caseOf(cases: readonly Case[], body: string): Case {
  const found = cases.find((item) => item.row.body === body);
  if (found === undefined) {
    throw new Error(`setup: the table no longer holds ${JSON.stringify(body)}`);
  }
  return found;
}

function substituteIds(text: string, ids: ReadonlyMap<string, string>): string {
  let written = text;
  for (const [table, real] of ids) {
    for (let length = table.length; length >= 8; length -= 1) {
      const short = table.slice(0, length);
      written = written.replaceAll(short, real.slice(0, length));
      written = written.replaceAll(short.toUpperCase(), real.slice(0, length).toUpperCase());
    }
  }
  return written;
}

function itemKindOf(reference: string): "ask" | "comment" | "message" | "block" {
  if (reference.includes("#b-")) return "block";
  if (reference.includes("/ask/")) return "ask";
  if (reference.includes("/comment/")) return "comment";
  if (reference.includes("/message/")) return "message";
  throw new Error(`setup: the table names an item of no kind this world makes: ${reference}`);
}

function casesFor(
  world: ReferenceWorld,
  questions: Readonly<Record<string, SettledQuestion>>
): Case[] {
  for (const body of [NO_ISSUE_ROW, ...Object.keys(EDITOR_EXCLUDED)]) {
    if (DISPATCH_TEXT_REFERENCES.filter((row) => row.body === body).length !== 1) {
      throw new Error(`setup: the table no longer holds exactly one ${JSON.stringify(body)}`);
    }
  }

  const issues = [world.host.key, world.target.key, world.other.key, world.acme.key];
  const named = new Set<string>([
    ...issues.map((key) => `dispatch://${key}`),
    ...Object.values(world.items).map((item) => item.reference),
    ...QUESTION_IDS.map((id) => askReference(world, questions, id)),
  ]);
  const document = new RegExp(
    `^dispatch://(?:(?:${issues.join("|")})/spec|${world.target.key}/artifact/notes-md(?:@v\\d+)?)$`
  );
  const made = (link: string) => named.has(link) || document.test(link);
  return DISPATCH_TEXT_REFERENCES.map((row, index) => {
    const ids = new Map(
      Object.entries(row.items ?? {}).map(([id, reference]) => [
        id,
        world.items[itemKindOf(reference)].id,
      ])
    );
    let body = substituteIds(row.body.replaceAll(row.origin ?? TABLE_ORIGIN, dashboardOrigin), ids);
    if (row.body === NO_ISSUE_ROW) {
      body = body.replace(HOST_KEY, NO_ISSUE_KEY);
    }
    const asks = new Map(
      Object.entries(row.questions ?? {}).map(([block, reference]) => [
        reference,
        askReference(world, questions, block),
      ])
    );
    const links = (row.links ?? row.refs).map((link) => asks.get(link) ?? substituteIds(link, ids));
    return { body, drawn: links.filter(made), index, links, row };
  });
}

function askReference(
  world: ReferenceWorld,
  questions: Readonly<Record<string, SettledQuestion>>,
  id: string
): string {
  const settled = questions[id];
  if (settled === undefined) {
    throw new Error(`setup: the question block ${id} never settled`);
  }
  return `dispatch://${world.host.key}/ask/${settled.id}`;
}

function standaloneKeys(body: string): string[] {
  const keys: string[] = [];
  for (const chunk of body.split(/\s+/)) {
    if (chunk.includes("://")) {
      continue;
    }
    for (const match of chunk.matchAll(/[A-Z][A-Z0-9]*-\d+/g)) {
      const before = match.index === 0 ? "" : (chunk[match.index - 1] ?? "");
      if (before === "" || "([\"'*_>`~|;".includes(before)) {
        keys.push(match[0]);
      }
    }
  }
  return keys;
}

async function issueStatus(key: string): Promise<number> {
  const response = await fetch(new URL(`/api/v1/issues/${encodeURIComponent(key)}`, baseUrl), {
    headers: await userHeaders(),
  });
  return response.status;
}

async function expectWorldHolds(world: ReferenceWorld, cases: readonly Case[]): Promise<void> {
  const statuses = new Map<string, Promise<number>>();
  const status = (key: string) => {
    let answered = statuses.get(key);
    if (answered === undefined) {
      answered = issueStatus(key);
      statuses.set(key, answered);
    }
    return answered;
  };
  const whole = new Map(
    Object.entries(world.items).map(([kind, item]) => [kind, item.id.toLowerCase()])
  );
  for (const item of cases) {
    for (const key of item.row.issues ?? []) {
      if ((await status(key)) !== 200) {
        throw new Error(`setup: ${rowName(item)} needs ${key}, which is missing`);
      }
    }
    for (const key of standaloneKeys(item.body)) {
      if (!(item.row.issues ?? []).includes(key) && (await status(key)) !== 404) {
        throw new Error(`setup: ${rowName(item)} needs ${key} to name no issue`);
      }
    }
    for (const link of item.links) {
      if (item.drawn.includes(link)) {
        continue;
      }
      const key = /^dispatch:\/\/([A-Z][A-Z0-9]{0,9}-[1-9]\d{0,8})$/.exec(link)?.[1];
      if (key !== undefined && (await status(key)) === 200) {
        throw new Error(
          `setup: ${rowName(item)} cites ${key}, which exists in this world but is not in drawn`
        );
      }
    }
    for (const [index, link] of (item.row.links ?? item.row.refs).entries()) {
      if (item.links[index] !== link) {
        continue;
      }
      const written = /\/(ask|comment|message)\/([^/?#]+)$|#b-(.+)$/.exec(link);
      const value = written?.[2] ?? written?.[3];
      const kind = written?.[3] === undefined ? written?.[1] : "block";
      if (value === undefined || kind === undefined || !isIdPrefix(value)) {
        continue;
      }
      if (whole.get(kind)?.startsWith(value.toLowerCase()) === true) {
        throw new Error(
          `setup: ${rowName(item)} writes ${value}, which this world's ${kind} id starts with`
        );
      }
    }
  }
}

function madeTitles(
  world: ReferenceWorld,
  questions: Readonly<Record<string, SettledQuestion>>,
  scope: string
): Map<string, string | NamedIssue> {
  return new Map<string, string | NamedIssue>([
    [`dispatch://${world.host.key}`, world.host],
    [`dispatch://${world.other.key}`, world.other],
    [`dispatch://${world.acme.key}`, world.acme],
    ...QUESTION_IDS.map(
      (id) => [askReference(world, questions, id), questionText(id, scope)] as const
    ),
  ]);
}

function readsAs(shown: string, title: string): string {
  const opening = shown.endsWith("…") ? shown.slice(0, -1) : shown;
  return title.startsWith(opening) && (shown === title || shown.endsWith("…")) ? title : shown;
}

async function expectMadeTitles(
  scope: Locator,
  selector: (reference: string) => string,
  titles: ReadonlyMap<string, string | NamedIssue>,
  item: Case
): Promise<void> {
  for (const link of new Set(item.links)) {
    const title = titles.get(link);
    if (title === undefined) {
      continue;
    }
    for (const each of await scope.locator(selector(link)).all()) {
      if (typeof title !== "string") {
        await test.step(`${rowName(item)}: ${link} reads as its status mark and its key`, () =>
          expectIssueReference(each, title));
        continue;
      }
      await expect
        .poll(async () => readsAs((await each.textContent()) ?? "", title), {
          message: `${rowName(item)}: ${link} reads as its title or the title's opening`,
        })
        .toBe(title);
    }
  }
}

interface DrawnReferences {
  readonly id: string | null;
  readonly links: readonly string[];
  readonly shown: readonly { readonly ref: string; readonly text: string }[];
  readonly unlinked: number;
}

function drawnReferences(
  elements: Locator,
  read: { readonly idAttribute?: string; readonly references: string; readonly scope: string }
): Promise<DrawnReferences[]> {
  return elements.evaluateAll(
    (all, { idAttribute, references, scope }) =>
      all.map((element) => {
        const root = element.querySelector(scope);
        const drawn = Array.from(root?.querySelectorAll(references) ?? []);
        return {
          id: idAttribute === undefined ? null : element.getAttribute(idAttribute),
          links: drawn.map(
            (reference) =>
              reference.getAttribute("data-dispatch-picture") ??
              reference.getAttribute("data-dispatch-missing") ??
              reference.getAttribute("data-dispatch-ref") ??
              ""
          ),
          shown: drawn.flatMap((reference) => {
            const ref = reference.getAttribute("data-dispatch-ref");
            return ref === null ? [] : [{ ref, text: reference.textContent ?? "" }];
          }),
          unlinked: root?.querySelectorAll("[data-dispatch-ref]:not(a[href])").length ?? 0,
        };
      }),
    read
  );
}

function titlesShown(
  shown: DrawnReferences["shown"],
  titles: ReadonlyMap<string, string | NamedIssue>
): string[] {
  return shown.flatMap(({ ref, text }) => {
    const title = titles.get(ref);
    return typeof title === "string" ? [readsAs(text, title)] : [];
  });
}

function titlesOf(item: Case, titles: ReadonlyMap<string, string | NamedIssue>): string[] {
  return item.links.flatMap((link) => {
    const title = titles.get(link);
    return typeof title === "string" ? [title] : [];
  });
}

function issueLinks(item: Case, titles: ReadonlyMap<string, string | NamedIssue>): Case {
  return { ...item, links: item.links.filter((link) => typeof titles.get(link) === "object") };
}

// SLOW(>=2s): the reference world, one reply per row of the shared table, and every reply read
test("a margin thread's replies link each reference the shared table links and nothing else, and a link opens its target", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000 + DISPATCH_TEXT_REFERENCES.length * 1_500);
  const world = await seedReferenceWorld();
  const cases = casesFor(world, world.questions).filter(
    (item) => !writesAnAmbiguousPrefix(item.row)
  );
  await expectWorldHolds(world, cases);
  const titles = madeTitles(world, world.questions, "spec");
  const root = await createComment(
    world.host.key,
    { anchor: { artifact: "spec", quote: ANCHOR }, body: "Where does each row stand?" },
    referenceAgent
  );
  expect(root.anchor?.quote).toBe(ANCHOR);
  for (const item of cases) {
    if (item.row.body === DECISION_BLOCK_ROW) {
      await seedDecisionBody({
        author: referenceAgent.actor,
        body: item.body,
        issueKey: world.host.key,
        replyTo: root.id,
      });
      continue;
    }
    if (item.row.refs.includes("dispatch://agent/a(b)c")) {
      const reply = await createComment(
        world.host.key,
        { body: "Text before the edit.", reply_to: root.id },
        referenceAgent
      );
      await editComment(reply.id, { body: item.body }, referenceAgent);
      continue;
    }
    await createComment(world.host.key, { body: item.body, reply_to: root.id }, referenceAgent);
  }

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openSpec(page, world.host.key, ANCHOR);
    const card = await openMarginThread(page, testInfo.project.name, root.id);
    const replies = card.locator("li[data-reply]");
    await expect(replies).toHaveCount(cases.length);
    const body = (item: Case) => replies.nth(cases.indexOf(item)).locator(RENDERED_BODY).first();
    const expected = cases.map((item) => ({
      links: [...item.links],
      row: rowName(item),
      titles: titlesOf(item, titles),
      unlinked: 0,
    }));
    await expect
      .poll(
        async () =>
          (
            await drawnReferences(replies, { references: FOUND_REFERENCE, scope: RENDERED_BODY })
          ).map((reply, at) => {
            const item = cases[at];
            return {
              links: reply.links,
              row: item === undefined ? `reply ${at}, which no row wrote` : rowName(item),
              titles: titlesShown(reply.shown, titles),
              unlinked: reply.unlinked,
            };
          }),
        {
          message:
            "each reply links its row's references, and each made question's as its question",
        }
      )
      .toEqual(expected);
    for (const item of cases) {
      await expectMadeTitles(
        body(item),
        (link) => `a[data-dispatch-ref="${link}"]`,
        titles,
        issueLinks(item, titles)
      );
    }

    await body(caseOf(cases, "See XCORE-1 here."))
      .getByRole("link", { exact: true, name: issueReferenceName(world.other) })
      .click();
    await expect(page).toHaveURL(new RegExp(`/issues/${OTHER_KEY}$`));
    await expect(page.getByRole("heading", { name: world.other.title }).first()).toBeVisible();

    await openSpec(page, world.host.key, ANCHOR);
    const reopened = await openMarginThread(page, testInfo.project.name, root.id);
    await reopened
      .locator("li[data-reply]")
      .nth(cases.indexOf(caseOf(cases, "See #q2 for the rollout.")))
      .getByRole("link", { exact: true, name: questionText("q2", "spec") })
      .click();
    await expect(page).toHaveURL(new RegExp(`/issues/${HOST_KEY}/spec#b-q2$`));
    const block = documentEditor(page).locator('[data-dispatch-ask-block="q2"]');
    await expect(block).toBeInViewport();
  } finally {
    await context.close();
  }
});

type PreviewRequestPhase = { route: "create" | "answer"; started: number; ended: number };
type PreviewWaitSamples = { samples: unknown[]; errors: string[] };

const PREVIEW_WAIT_QUERY = `select json_build_object(
  'at', extract(epoch from clock_timestamp()) * 1000,
  'active', coalesce(json_agg(json_build_object(
    'pid', pid, 'application', application_name, 'state', state,
    'waitType', wait_event_type, 'waitEvent', wait_event, 'queryId', query_id::text,
    'verb', lower(substring(ltrim(query) from '^[[:alpha:]]+'))
  )) filter (where pid is not null), '[]'::json)
) from pg_stat_activity
where datname = current_database() and pid <> pg_backend_pid()
  and state in ('active', 'idle in transaction', 'idle in transaction (aborted)');`;

function previewCPUState(): unknown {
  const cgroup = /^0::(\/.*)$/m.exec(readFileSync("/proc/self/cgroup", "utf8"))?.[1];
  if (cgroup === undefined) return { error: "the test process has no cgroup v2 path" };
  const read = (path: string): string | null => {
    try {
      return readFileSync(path, "utf8").trim();
    } catch {
      return null;
    }
  };
  const levels = [];
  let entry = cgroup;
  for (;;) {
    const dir = join("/sys/fs/cgroup", entry);
    levels.push({
      entry,
      max: read(join(dir, "cpu.max")),
      stat: read(join(dir, "cpu.stat")),
      pressure: read(join(dir, "cpu.pressure")),
    });
    if (entry === "/") break;
    entry = dirname(entry);
  }
  const allowed = /^Cpus_allowed_list:\s*(.*)$/m.exec(read("/proc/self/status") ?? "")?.[1];
  return { cgroup, allowed, levels, hostPressure: read("/proc/pressure/cpu") };
}

async function previewPostgresState(): Promise<unknown> {
  const reading = JSON.parse(await sql(`select json_build_object(
    'dataDirectory', current_setting('data_directory'),
    'settings', (select json_object_agg(name, setting || coalesce(' ' || unit, ''))
      from pg_settings where name in ('fsync', 'synchronous_commit', 'full_page_writes',
        'shared_buffers', 'wal_level', 'wal_sync_method', 'max_wal_size', 'checkpoint_timeout',
        'track_io_timing', 'track_wal_io_timing', 'log_lock_waits', 'deadlock_timeout')),
    'wal', (select to_jsonb(w) from pg_stat_wal w),
    'io', (select json_agg(to_jsonb(i)) from pg_stat_io i where object = 'wal'),
    'database', (select to_jsonb(d) from pg_stat_database d where datname = current_database())
  )`)) as { dataDirectory: string };
  const fs = statfsSync(reading.dataDirectory);
  return { ...reading, fsType: fs.type, blockBytes: fs.bsize, availableBlocks: fs.bavail };
}

function startPreviewWaitSamples(): () => Promise<PreviewWaitSamples> {
  const psql = spawnPsql("dispatch-e2e-preview-waits");
  const samples: unknown[] = [];
  const errors: string[] = [];
  const lines = createInterface({ input: psql.stdout, crlfDelay: Infinity });
  lines.on("line", (line) => {
    if (!line.startsWith("{")) return;
    try {
      samples.push(JSON.parse(line));
    } catch {
      errors.push("a sample was not valid JSON");
    }
  });
  psql.stderr.setEncoding("utf8").on("data", (chunk: string) => errors.push(chunk));
  psql.stdin.on("error", (error) => errors.push(error.message));
  psql.on("error", (error) => errors.push(error.message));
  const closed = new Promise<void>((resolve) => psql.once("close", () => resolve()));
  psql.stdin.end(`${PREVIEW_WAIT_QUERY}\n\\watch 0.05\n`);
  return async () => {
    psql.kill("SIGTERM");
    await closed;
    lines.close();
    return { samples, errors };
  };
}

// SLOW(>=2s): the reference world, one answered ask per row of the shared table, and every row's
test("the one-line preview shows each reference the shared table links as its target's name, an issue as its status mark and its key", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000 + DISPATCH_TEXT_REFERENCES.length * 1_500);
  const world = await seedReferenceWorld();
  const cases = casesFor(world, world.questions).filter(
    (item) =>
      !writesAnAmbiguousPrefix(item.row) &&
      item.row.body.length <= 160 &&
      !item.row.body.includes("\n")
  );
  await expectWorldHolds(world, cases);
  const titles = madeTitles(world, world.questions, "spec");
  const profiling = process.env.DISPATCH_E2E_LEG_NAME === "full-shard-2020";
  if (profiling) {
    await sql("create extension if not exists pg_stat_statements");
    await sql(`select pg_stat_statements_reset(0,
      (select oid from pg_database where datname = current_database()), 0)`);
  }
  const beforePostgres = profiling ? await previewPostgresState() : null;
  const beforeCPU = profiling ? previewCPUState() : null;
  const stopSamples = profiling ? startPreviewWaitSamples() : null;
  const phases: PreviewRequestPhase[] = [];
  const now = () => performance.timeOrigin + performance.now();
  const asks = new Map<Case, string>();
  let sampled: PreviewWaitSamples | undefined;
  try {
    for (const item of cases) {
      const createdAt = now();
      const ask = await createAsk(
        world.host.key,
        { options: [{ label: "Yes" }, { label: "No" }], question: item.body },
        referenceAgent
      );
      const answeredAt = now();
      await answerAsk(ask.id, { expected_edited_at: null, selected: ["Yes"] });
      if (profiling) {
        phases.push({ route: "create", started: createdAt, ended: answeredAt });
        phases.push({ route: "answer", started: answeredAt, ended: now() });
      }
      asks.set(item, ask.id);
    }
  } finally {
    sampled = await stopSamples?.();
  }
  if (sampled) {
    const afterCPU = previewCPUState();
    const afterPostgres = await previewPostgresState();
    await testInfo.attach("reference-preview PostgreSQL waits", {
      body: JSON.stringify({ ...sampled, phases, beforePostgres, afterPostgres, beforeCPU, afterCPU }),
      contentType: "application/json",
    });
    expect.soft(sampled.errors, "the wait sampler ran without errors").toEqual([]);
    expect.soft(sampled.samples.length, "the wait sampler observed the writes").toBeGreaterThan(10);
    expect.soft(phases.length, "the wait sampler recorded every real write").toBe(cases.length * 2);
  }
  const profile = profiling
    ? await sql(`
    with measured as materialized (
      select queryid::text, toplevel, calls, plans, rows,
             round(total_plan_time::numeric, 3) as plan_ms,
             round(total_exec_time::numeric, 3) as exec_ms,
             shared_blks_hit, shared_blks_read,
             round(shared_blk_read_time::numeric, 3) as shared_read_ms,
             round(shared_blk_write_time::numeric, 3) as shared_write_ms,
             btrim(regexp_replace(query, '[[:space:]]+', ' ', 'g')) as statement
      from pg_stat_statements
      where dbid = (select oid from pg_database where datname = current_database())
        and calls > 0
    ), ranked as (
      select *, row_number() over (
        partition by toplevel order by plan_ms + exec_ms desc, queryid
      ) as rank
      from measured
    )
    select json_build_object(
      'matchingCreateCalls', coalesce((select sum(calls) from measured where toplevel
        and starts_with(statement, 'insert into asks (id, issue_key, artifact_id, block_id,')), 0),
      'matchingSettleCalls', coalesce((select sum(calls) from measured where toplevel
        and starts_with(statement, 'update asks set state = ')), 0),
      'projectedAnswers', (select count(*) from person_answers where login = 'alice'
        and issue_key = 'CORE-1' and event_id is not null),
      'observedQueries', (select count(*) from measured),
      'commitStatements', (select json_agg(measured) from measured
        where statement ~* '^(commit|end)($|[ ;])'),
      'statements', (select json_agg(ranked order by toplevel desc, rank)
        from ranked)
    )
      `)
    : undefined;
  if (profile !== undefined) {
    await testInfo.attach("reference-preview SQL profile", {
      body: profile,
      contentType: "application/json",
    });
  }
  const questions = new Map<string, string>();
  for (let offset = 0; ; ) {
    const listed = await listMyAnswers({ limit: 50, offset });
    const rows = listed.rows ?? [];
    for (const row of rows) {
      questions.set(row.ask_id, row.question);
    }
    offset += rows.length;
    if (rows.length === 0 || offset >= listed.total) {
      break;
    }
  }
  expect(questions.size).toBe(asks.size);
  for (const [item, ask] of asks) {
    expect(questions.get(ask), rowName(item)).toBe(item.body);
  }

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(DONE);
    const rows = inboxList(page).locator("[data-inbox-row]");
    const more = page.locator('[data-inbox-show-more="done"]');
    await expect(async () => {
      if (await more.isVisible()) {
        await more.evaluate((button: HTMLElement) => button.focus({ preventScroll: true }));
        await page.keyboard.press("Enter");
      }
      expect(Number(await rows.first().getAttribute("aria-setsize"))).toBe(asks.size);
    }).toPass();
    await expect(more).toHaveCount(0);
    const byAsk = new Map([...asks].map(([item, ask]) => [ask, item]));
    const drawn = await loadedDoneIds(page, asks.size, async (ask) => {
      const item = byAsk.get(ask);
      if (item === undefined) throw new Error(`Done drew an unseeded answered ask: ${ask}`);
      await expect(answeredQuestionPreview(page, ask), rowName(item)).toBeVisible();
      await expect
        .poll(
          async () => {
            const [preview] = await drawnReferences(inboxRow(page, ask), {
              references: FOUND_REFERENCE,
              scope: ANSWER_PREVIEW,
            });
            return {
              links: preview?.links ?? [],
              titles: titlesShown(preview?.shown ?? [], titles),
              unlinked: preview?.unlinked ?? 0,
            };
          },
          { message: rowName(item) }
        )
        .toEqual({ links: [...item.links], titles: titlesOf(item, titles), unlinked: 0 });
      await expectMadeTitles(
        answeredQuestionPreview(page, ask),
        (link) => `[data-dispatch-ref="${link}"]`,
        titles,
        issueLinks(item, titles)
      );
    });
    expect(new Set(drawn)).toEqual(new Set(byAsk.keys()));
    if (profile !== undefined) {
      const observed = JSON.parse(profile) as {
        matchingCreateCalls: number;
        matchingSettleCalls: number;
        projectedAnswers: number;
        observedQueries: number;
      };
      expect(observed.observedQueries, "the profile covered the private database").toBeGreaterThan(0);
      expect(observed.matchingCreateCalls, "the profile saw each question insert").toBe(asks.size);
      expect(observed.matchingSettleCalls, "the profile saw each answer state write").toBe(asks.size);
      expect(observed.projectedAnswers, "the answer events fed the real projection").toBe(asks.size);
    }
  } finally {
    await context.close();
  }
});

const DOCUMENT = { name: "table-rows.md", slug: "table-rows-md" } as const;

function marker(index: number): string {
  return `Row ${index}.`;
}

const DRAWN_LINK = "a.dispatch-reference, a .dispatch-reference[data-dispatch-href]";

function drawnTitlesByRow(page: Page): Promise<Record<string, string[]>> {
  return documentEditor(page).evaluate((root, drawnLink) => {
    const drawn: Record<string, string[]> = {};
    let current: string[] | undefined;
    for (const block of Array.from(root.children)) {
      const found = /^Row (\d+)\.$/.exec(block.textContent?.trim() ?? "");
      if (found !== null && found[1] !== undefined) {
        current = [];
        drawn[found[1]] = current;
        continue;
      }
      if (current === undefined) {
        continue;
      }
      for (const title of Array.from(block.querySelectorAll(drawnLink))) {
        current.push(
          title.getAttribute("data-dispatch-ref") ?? title.getAttribute("data-dispatch-href") ?? ""
        );
      }
    }
    return drawn;
  }, DRAWN_LINK);
}

// SLOW(>=2s): the reference world, a document of every row of the shared table, and every
test("the live editor draws each reference the shared table links whose target exists, follows it, and leaves the stored text as written", async ({
  browser,
}) => {
  test.setTimeout(60_000 + DISPATCH_TEXT_REFERENCES.length * 1_500);
  const world = await seedReferenceWorld();
  const written = casesFor(world, world.questions).filter(
    (item) => EDITOR_EXCLUDED[item.row.body] === undefined && !writesAnAmbiguousPrefix(item.row)
  );
  const content = [
    ...QUESTION_IDS.map((id) => questionBlock(id, DOCUMENT.slug)),
    ...written.flatMap((item) => [marker(item.index), item.body]),
    "",
  ].join("\n\n");
  const uploaded = await createIssueArtifact(
    world.host.key,
    { content, name: DOCUMENT.name },
    referenceAgent
  );
  expect(uploaded.artifact.slug).toBe(DOCUMENT.slug);
  const questions = await settledQuestions(world.host.key, DOCUMENT.slug, QUESTION_IDS);
  const cases = casesFor(world, questions).filter(
    (item) => EDITOR_EXCLUDED[item.row.body] === undefined && !writesAnAmbiguousPrefix(item.row)
  );
  await expectWorldHolds(world, cases);
  const titles = madeTitles(world, questions, DOCUMENT.slug);
  const stored = (await getArtifactText(uploaded.artifact.id)).markdown;

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const open = async () => {
      await page.goto(`/issues/${world.host.key}/artifacts/${DOCUMENT.slug}`);
      await expect(documentEditor(page)).toContainText(questionText("q2", DOCUMENT.slug));
      await expect(connectedDot(page)).toHaveText("connected");
    };
    await open();
    const expected = Object.fromEntries(cases.map((item) => [String(item.index), [...item.drawn]]));
    await expect.poll(() => drawnTitlesByRow(page), { timeout: 60_000 }).toEqual(expected);
    const read = new Set<string>();
    for (const item of cases) {
      const links = item.links.filter((link) => !read.has(link));
      for (const link of links) read.add(link);
      await expectMadeTitles(
        documentEditor(page),
        (link) =>
          `.dispatch-reference[data-dispatch-ref="${link}"], .dispatch-reference[data-dispatch-href="${link}"]`,
        titles,
        { ...item, links }
      );
    }
    await expect(documentEditor(page).locator(DRAWN_LINK).filter({ visible: false })).toHaveCount(
      0
    );

    await documentEditor(page)
      .locator(`a.dispatch-reference[data-dispatch-href="dispatch://${world.other.key}"]`)
      .first()
      .click();
    await expect(page).toHaveURL(new RegExp(`/issues/${OTHER_KEY}$`));
    await expect(page.getByRole("heading", { name: world.other.title }).first()).toBeVisible();
    expect((await getArtifactText(uploaded.artifact.id)).markdown).toBe(stored);

    await open();
    const question = documentEditor(page)
      .locator("p")
      .filter({ hasText: /^See .*#q2 for the rollout\.$/ })
      .locator("a.dispatch-reference");
    await expect(question).toHaveAttribute(
      "data-dispatch-href",
      askReference(world, questions, "q2")
    );
    const block = documentEditor(page).locator('[data-dispatch-ask-block="q2"]');
    await expect(question).toBeVisible();
    await expect(block).not.toBeInViewport();
    await question.click();
    await expect(page).toHaveURL(
      new RegExp(`/issues/${HOST_KEY}/artifacts/${DOCUMENT.slug}#b-q2$`)
    );
    await expect(block).toBeInViewport();
    expect((await getArtifactText(uploaded.artifact.id)).markdown).toBe(stored);
  } finally {
    await context.close();
  }
});
