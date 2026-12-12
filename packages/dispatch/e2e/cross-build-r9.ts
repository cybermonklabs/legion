import { appendFileSync, readFileSync, writeFileSync } from "node:fs";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type {} from "../web/src/features/doc/editor";
import {
  createIssue,
  createPriority,
  createProject,
  endPriority,
  getIssueArtifactText,
  listPriorities,
} from "./api";
import { connectedDot, documentEditor } from "./editor";
import type { DispatchProcess } from "./harness-processes";
import { sql } from "./psql";
import { type BrowserContext, expect, type Locator, test } from "./test";

interface Member {
  readonly sources: readonly { readonly file: string; readonly id: string }[];
  readonly tree: DocumentJSON;
}
interface Batch {
  readonly members: readonly Member[];
  readonly tree: DocumentJSON;
  readonly spans: readonly { readonly start: number; readonly size: number }[];
}
interface Capture {
  readonly raw: DocumentJSON;
  readonly shape: DocumentJSON;
  readonly original?: DocumentJSON;
  readonly markdown: string | null;
  readonly writeError?: string;
}
const fixture: {
  readonly archive_sha256: string;
  readonly dedupe_rule: string;
  readonly source_counts: Readonly<Record<string, number>>;
  readonly members: readonly Member[];
} = JSON.parse(readFileSync(new URL("./fixtures/r9-member-trees.json", import.meta.url), "utf8"));

function batches(): Batch[] {
  const result: Batch[] = [];
  let members: Member[] = [];
  let content: DocumentJSON[] = [];
  let spans: { start: number; size: number }[] = [];
  let labels = new Set<string>();
  const flush = () => {
    if (members.length === 0) return;
    result.push({ members, spans, tree: { type: "doc", content } });
    members = [];
    content = [];
    spans = [];
    labels = new Set();
  };
  for (const member of fixture.members) {
    const ownLabels = new Set<string>();
    const visit = (node: DocumentJSON): void => {
      if (node.type === "footnote_definition") ownLabels.add(String(node.attrs?.label));
      node.content?.forEach(visit);
    };
    visit(member.tree);
    if (members.length === 64 || [...ownLabels].some((label) => labels.has(label))) flush();
    if (members.length > 0) content.push({ type: "hr" });
    spans.push({ start: content.length, size: member.tree.content?.length ?? 0 });
    members.push(member);
    content.push(...(member.tree.content ?? []));
    for (const label of ownLabels) labels.add(label);
  }
  flush();
  return result;
}

async function capture(
  editor: Locator,
  install?: DocumentJSON,
  shape?: DocumentJSON
): Promise<Capture> {
  const text = await editor.evaluate((dom, args) => {
    const { install, shape } = JSON.parse(args) as { install?: DocumentJSON; shape?: DocumentJSON };
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) throw new Error("the editor has no test handle");
    const schema = handle.view.state.schema;
    type Node = typeof handle.view.state.doc;
    const build = (node: DocumentJSON): Node =>
      node.type === "text"
        ? schema.text(
            node.text ?? "",
            node.marks?.map((mark) => schema.mark(mark.type, mark.attrs))
          )
        : schema.node(
            node.type,
            node.attrs,
            node.content?.map(build),
            node.marks?.map((mark) => schema.mark(mark.type, mark.attrs))
          );
    const attrs = (
      values: Readonly<Record<string, unknown>>,
      defaults: Readonly<Record<string, { default?: unknown }>> | undefined
    ) =>
      Object.fromEntries(
        Object.entries(values)
          .filter(
            ([key, value]) =>
              key !== "blockId" &&
              !(
                defaults?.[key] !== undefined &&
                Object.hasOwn(defaults[key], "default") &&
                JSON.stringify(value) === JSON.stringify(defaults[key].default)
              )
          )
          .sort(([a], [b]) => a.localeCompare(b))
      );
    const canonical = (node: Node): DocumentJSON => {
      const attributes = attrs(node.attrs, node.type.spec.attrs);
      const marks = node.marks.map((mark) => {
        const attributes = attrs(mark.attrs, mark.type.spec.attrs);
        return {
          type: mark.type.name,
          ...(Object.keys(attributes).length ? { attrs: attributes } : {}),
        };
      });
      const content: DocumentJSON[] = [];
      node.forEach((child) => {
        content.push(canonical(child));
      });
      return {
        type: node.type.name,
        ...(node.text === undefined ? {} : { text: node.text }),
        ...(Object.keys(attributes).length ? { attrs: attributes } : {}),
        ...(marks.length ? { marks } : {}),
        ...(content.length ? { content } : {}),
      };
    };
    const original = install === undefined ? undefined : canonical(build(install));
    if (install !== undefined) handle.setDocumentJSON(install);
    let markdown: string | null = null;
    let writeError: string | undefined;
    try {
      markdown = handle.getMarkdown();
    } catch (error) {
      writeError = String(error);
    }
    return JSON.stringify({
      raw: handle.view.state.doc.toJSON(),
      shape: canonical(shape === undefined ? handle.view.state.doc : build(shape)),
      original,
      markdown,
      writeError,
    });
  }, JSON.stringify({ install, shape }));
  return JSON.parse(text) as Capture;
}

type Stage = "installed" | "persisted" | "retained" | "reloaded";
type Outcome =
  | "saved exactly"
  | "changed tree"
  | "not saved"
  | "no version"
  | "unmeasured"
  | "error";
type Surface = "priority" | "document";
const OUTCOMES: readonly Outcome[] = [
  "saved exactly",
  "changed tree",
  "not saved",
  "no version",
  "unmeasured",
  "error",
];

const ruleIndexes = (nodes: readonly DocumentJSON[]) =>
  nodes.flatMap((node, index) => (node.type === "hr" ? [index] : []));

/**
 * Each member's roots in `actual`. The members are cut at the batch's separating rules, so a member
 * whose own root count changed still lines up while every rule survives; a batch that gained or
 * lost a rule gives positions only to the members before its first changed root.
 */
function memberSlices(batch: Batch, original: DocumentJSON, actual: DocumentJSON | undefined) {
  if (actual === undefined) return batch.members.map(() => null);
  const expected = original.content ?? [];
  const got = actual.content ?? [];
  const expectedRules = ruleIndexes(expected);
  const actualRules = ruleIndexes(got);
  if (expectedRules.length === actualRules.length)
    return batch.spans.map(({ start, size }) => {
      const before = expectedRules.indexOf(start - 1);
      const after = expectedRules.indexOf(start + size);
      return got.slice(
        before < 0 ? 0 : actualRules[before] + 1,
        after < 0 ? got.length : actualRules[after]
      );
    });
  let same = 0;
  while (same < expected.length && JSON.stringify(expected[same]) === JSON.stringify(got[same]))
    same++;
  return batch.spans.map(({ start, size }) =>
    start + size <= same ? got.slice(start, start + size) : null
  );
}

/** Where two root lists first differ, named by node type and the field that differs. */
function difference(
  expected: readonly DocumentJSON[],
  got: readonly DocumentJSON[],
  parent: string
): string {
  for (let index = 0; index < Math.max(expected.length, got.length); index++) {
    const a = expected[index];
    const b = got[index];
    if (a === undefined) return `${parent} gains ${b.type}`;
    if (b === undefined) return `${parent} loses ${a.type}`;
    if (JSON.stringify(a) === JSON.stringify(b)) continue;
    if (a.type !== b.type) return `${a.type} becomes ${b.type} in ${parent}`;
    const attrsA: Readonly<Record<string, unknown>> = a.attrs ?? {};
    const attrsB: Readonly<Record<string, unknown>> = b.attrs ?? {};
    const keys = [...new Set([...Object.keys(attrsA), ...Object.keys(attrsB)])]
      .filter((key) => JSON.stringify(attrsA[key]) !== JSON.stringify(attrsB[key]))
      .sort();
    if (keys.length > 0) return `${a.type} ${keys.join(",")} in ${parent}`;
    if (JSON.stringify(a.marks ?? []) !== JSON.stringify(b.marks ?? [])) {
      const names = (node: DocumentJSON) => node.marks?.map(({ type }) => type).join("+") || "none";
      return `${a.type} marks ${names(a)} become ${names(b)} in ${parent}`;
    }
    if (a.text !== b.text) return `text in ${parent}`;
    return difference(a.content ?? [], b.content ?? [], a.type);
  }
  return `${parent} unchanged`;
}

/** The member's part of a Markdown text cut at top-level rules, or the whole text when they do not line up. */
function markdownOf(markdown: unknown, batch: Batch, member: number) {
  if (typeof markdown !== "string") return null;
  const parts = markdown.split(/\n\n(?:\*\*\*|---|___)\n\n/);
  const rules = ruleIndexes(batch.tree.content ?? []);
  if (parts.length !== rules.length + 1) return { whole: true, text: markdown };
  const { start, size } = batch.spans[member];
  const before = rules.indexOf(start - 1);
  const after = rules.indexOf(start + size);
  return {
    whole: false,
    text: parts.slice(before + 1, after < 0 ? parts.length : after + 1).join("\n\n***\n\n"),
  };
}

async function documentState(id: string): Promise<{
  readonly pending: unknown;
  readonly versions: readonly { readonly number: number; readonly renderer: number }[];
}> {
  return JSON.parse(
    await sql(
      `select jsonb_build_object('pending', (select to_jsonb(p) from doc_settlements_pending p where artifact_id='${id}'), 'versions', coalesce((select jsonb_agg(jsonb_build_object('number',number,'renderer',renderer_version) order by number) from artifact_versions where artifact_id='${id}'),'[]'::jsonb))::text`
    )
  );
}

interface SurfaceResult {
  readonly outcome?: Outcome;
  readonly original?: DocumentJSON;
  readonly stages?: Partial<Record<Stage, DocumentJSON | undefined>>;
  readonly pageWrite?: unknown;
  readonly stored?: unknown;
  readonly detail?: unknown;
  readonly settlement?: {
    readonly textChanged: boolean;
    readonly versionWritten: boolean;
    readonly pending: unknown;
    readonly versions: readonly { readonly number: number; readonly renderer: number }[];
  };
}

export async function runR9MemberMatrix(
  context: BrowserContext,
  server: DispatchProcess,
  cell: string
): Promise<void> {
  expect(fixture.archive_sha256).toBe(
    "1f9792ec7c0523a91c2d38af3265baa3b061ba979f53389312c0234c23a03f32"
  );
  expect(fixture.members).toHaveLength(10198);
  expect(fixture.members.reduce((sum, member) => sum + member.sources.length, 0)).toBe(10310);
  const on = { process: server, headers: { "Dispatch-Trees": "1" } };
  await createProject({ key: "R9M", name: "Original member save matrix" }, on);
  await context.addInitScript(() => {
    window.__dispatchEditorHandles = new WeakMap();
  });
  const membersFile = test.info().outputPath("r9-members.jsonl");
  writeFileSync(membersFile, "");
  const counts = {
    priority: Object.fromEntries(OUTCOMES.map((outcome) => [outcome, 0])) as Record<
      Outcome,
      number
    >,
    document: Object.fromEntries(OUTCOMES.map((outcome) => [outcome, 0])) as Record<
      Outcome,
      number
    >,
  };
  const classes = new Map<
    string,
    {
      surface: Surface;
      name: string;
      count: number;
      example: { batch: number; member: number; sources: Member["sources"] } & Record<
        string,
        unknown
      >;
    }
  >();
  const record = (surface: Surface, batchIndex: number, batch: Batch, result: SurfaceResult) => {
    const lines: string[] = [];
    const original = result.original ?? batch.tree;
    const stages = ["installed", "persisted", "retained", "reloaded"] as const;
    const slices = new Map(
      stages.map((stage) => [
        stage,
        result.stages !== undefined ? memberSlices(batch, original, result.stages[stage]) : null,
      ])
    );
    batch.members.forEach((member, index) => {
      const expected =
        original.content?.slice(
          batch.spans[index].start,
          batch.spans[index].start + batch.spans[index].size
        ) ?? [];
      let outcome: Outcome = result.outcome ?? "saved exactly";
      let name: string | undefined = result.outcome === undefined ? undefined : `${result.outcome}`;
      if (result.outcome === undefined)
        for (const stage of stages) {
          const got = slices.get(stage)?.[index];
          if (got === null || got === undefined) {
            outcome = "unmeasured";
            name =
              result.stages?.[stage] === undefined
                ? `${stage}: no tree to read`
                : `${stage}: roots no longer line up with the batch's rules`;
            break;
          }
          if (JSON.stringify(got) !== JSON.stringify(expected)) {
            outcome = "changed tree";
            name = `${stage}: ${difference(expected, got, "doc")}`;
            break;
          }
        }
      counts[surface][outcome]++;
      lines.push(
        JSON.stringify({
          batch: batchIndex,
          member: index,
          sources: member.sources,
          surface,
          outcome,
          class: name ?? null,
          ...(outcome === "no version" ? { settlement: result.settlement } : {}),
        })
      );
      if (name === undefined) return;
      const key = `${surface}\0${name}`;
      const held = classes.get(key);
      if (held !== undefined) {
        held.count++;
        return;
      }
      classes.set(key, {
        surface,
        name,
        count: 1,
        example: {
          batch: batchIndex,
          member: index,
          sources: member.sources,
          original: expected,
          pageWrite: markdownOf(result.pageWrite, batch, index),
          stored: markdownOf(result.stored, batch, index),
          readBack: Object.fromEntries(
            stages.map((stage) => [stage, slices.get(stage)?.[index] ?? null])
          ),
          detail: result.detail ?? null,
        },
      });
    });
    appendFileSync(membersFile, `${lines.join("\n")}\n`);
  };
  try {
    for (const [index, batch] of batches().entries()) {
      const page = await context.newPage();
      page.on("dialog", (dialog) => dialog.accept());
      const priority = await createPriority(
        { title: `R9 ${cell} batch ${index}`, owner: "alice", description: "R9 seed." },
        on
      );
      let priorityResult: SurfaceResult;
      try {
        await page.goto(`/priorities/${priority.id}`);
        const editor = page.getByRole("textbox", { exact: true, name: "Description" });
        await expect
          .poll(() => editor.evaluate((dom) => window.__dispatchEditorHandles?.has(dom) ?? false))
          .toBe(true);
        await editor.focus();
        const response = page
          .waitForResponse(
            (answer) =>
              answer.request().method() === "PATCH" &&
              new URL(answer.url()).pathname === `/api/v1/priorities/${priority.id}`,
            { timeout: 10000 }
          )
          .then(async (answer) => ({
            status: answer.status(),
            request: answer.request().postData(),
            body: await answer.text(),
          }))
          .catch((error: unknown) => ({ error: String(error) }));
        const before = await capture(editor, batch.tree);
        await editor.blur();
        const answer = await response;
        const persisted = (await listPriorities({}, on)).priorities?.find(
          ({ id }) => id === priority.id
        );
        const retained = await capture(editor);
        const persistedShape =
          persisted?.description_tree === undefined
            ? undefined
            : (await capture(editor, undefined, persisted.description_tree)).shape;
        await page.reload();
        await expect
          .poll(() => editor.evaluate((dom) => window.__dispatchEditorHandles?.has(dom) ?? false))
          .toBe(true);
        const reloaded = await capture(editor);
        const stored = JSON.parse(
          await sql(
            `select coalesce(to_jsonb(attributes->>'description'),'null'::jsonb)::text from priority_nodes where kind='priority' and id='${priority.id}'`
          )
        );
        const sentBody: unknown =
          "request" in answer && answer.request ? JSON.parse(answer.request) : undefined;
        const sent =
          sentBody !== null && typeof sentBody === "object" && "description" in sentBody
            ? sentBody.description
            : undefined;
        priorityResult = {
          outcome: "status" in answer && answer.status === 200 ? undefined : "not saved",
          original: before.original,
          stages: {
            installed: before.shape,
            persisted: persistedShape,
            retained: retained.shape,
            reloaded: reloaded.shape,
          },
          pageWrite: sent ?? before.markdown,
          stored,
          detail: {
            response:
              "status" in answer
                ? { status: answer.status, body: answer.body.slice(0, 2000) }
                : answer,
            writeError: before.writeError ?? null,
          },
        };
      } catch (error) {
        priorityResult = { outcome: "error", detail: String(error) };
      }
      record("priority", index, batch, priorityResult);
      let documentResult: SurfaceResult;
      try {
        const issue = await createIssue(
          { project: "R9M", title: `R9 ${cell} batch ${index}`, spec: "R9 seed.", force: true },
          on
        );
        const id = issue.primary_artifact_id;
        await page.goto(`/issues/${issue.key}/spec`);
        const editor = documentEditor(page);
        await expect(connectedDot(page)).toHaveText("connected");
        await expect
          .poll(() => editor.evaluate((dom) => window.__dispatchEditorHandles?.has(dom) ?? false))
          .toBe(true);
        const before = await capture(editor, batch.tree);
        const textChanged = await expect
          .poll(async () => (await getIssueArtifactText(issue.key, "spec", on)).markdown, {
            timeout: 10000,
          })
          .not.toBe("R9 seed.\n")
          .then(
            () => true,
            () => false
          );
        const versionWritten = await expect
          .poll(
            async () =>
              Number(await sql(`select count(*) from artifact_versions where artifact_id='${id}'`)),
            { timeout: 10000 }
          )
          .toBeGreaterThan(1)
          .then(
            () => true,
            () => false
          );
        const persisted = await getIssueArtifactText(issue.key, "spec", on);
        const retained = await capture(editor);
        const persistedShape =
          persisted.markdown_tree === undefined
            ? undefined
            : (await capture(editor, undefined, persisted.markdown_tree)).shape;
        const saved = await documentState(id);
        await page.reload();
        await expect
          .poll(() => editor.evaluate((dom) => window.__dispatchEditorHandles?.has(dom) ?? false))
          .toBe(true);
        const reloaded = await capture(editor);
        const versionCount = saved.versions.length;
        documentResult = {
          outcome:
            persisted.markdown === "R9 seed.\n"
              ? "not saved"
              : versionCount > 1
                ? undefined
                : "no version",
          original: before.original,
          settlement: { textChanged, versionWritten, ...saved },
          stages: {
            installed: before.shape,
            persisted: persistedShape,
            retained: retained.shape,
            reloaded: reloaded.shape,
          },
          pageWrite: before.markdown,
          stored: persisted.markdown,
          detail: { versions: versionCount, writeError: before.writeError ?? null },
        };
      } catch (error) {
        documentResult = { outcome: "error", detail: String(error) };
      } finally {
        await page.close();
        await endPriority(priority.id, on);
      }
      record("document", index, batch, documentResult);
    }
  } finally {
    const ordered = [...classes.values()].sort((a, b) => b.count - a.count);
    writeFileSync(
      test.info().outputPath("r9-examples.json"),
      JSON.stringify({ cell, archive_sha256: fixture.archive_sha256, counts, classes: ordered })
    );
    console.log(
      `R9-CELL ${JSON.stringify({ cell, archive_sha256: fixture.archive_sha256, members: fixture.members.length, counts })}`
    );
    for (const { surface, name, count, example } of ordered) {
      const { batch, member, sources } = example;
      console.log(
        `R9-CLASS ${JSON.stringify({ cell, surface, class: name, count, example: { batch, member, sources } })}`
      );
    }
  }
  expect(
    counts.priority["saved exactly"],
    `${cell}: priority members saved exactly; classes in r9-examples.json`
  ).toBe(fixture.members.length);
  expect(
    counts.document["saved exactly"],
    `${cell}: document members saved exactly; classes in r9-examples.json`
  ).toBe(fixture.members.length);
}
