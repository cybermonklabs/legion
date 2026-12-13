import { readFileSync } from "node:fs";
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

function differences(batch: Batch, original: DocumentJSON, actual: DocumentJSON | undefined) {
  return batch.members.flatMap((member, index) => {
    const span = batch.spans[index];
    const expected = original.content?.slice(span.start, span.start + span.size);
    const got = actual?.content?.slice(span.start, span.start + span.size);
    const expectedRoots = original.content?.length ?? 0;
    const actualRoots = actual?.content?.length ?? 0;
    return expectedRoots === actualRoots && JSON.stringify(expected) === JSON.stringify(got)
      ? []
      : [
          {
            member: index,
            sources: member.sources,
            expected,
            actual: got ?? null,
            expectedRoots,
            actualRoots,
          },
        ];
  });
}

async function versions(id: string): Promise<unknown> {
  return JSON.parse(
    await sql(
      `select coalesce(jsonb_agg(jsonb_build_object('number',number,'renderer',renderer_version,'named',named,'markdown',markdown) order by number),'[]'::jsonb)::text from artifact_versions where artifact_id='${id}'`
    )
  );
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
  const soft = expect.configure({ soft: true });
  const on = { process: server, headers: { "Dispatch-Trees": "1" } };
  await createProject({ key: "R9M", name: "Original member save matrix" }, on);
  await context.addInitScript(() => {
    window.__dispatchEditorHandles = new WeakMap();
  });
  const totals = {
    members: fixture.members.length,
    visited: 0,
    priorityAttempted: 0,
    documentAttempted: 0,
    prioritySavedExactly: 0,
    documentSavedExactly: 0,
  };
  for (const [index, batch] of batches().entries()) {
    totals.visited += batch.members.length;
    const page = await context.newPage();
    page.on("dialog", (dialog) => dialog.accept());
    const frames: { direction: string; payload: string }[] = [];
    page.on("websocket", (socket) => {
      if (!new URL(socket.url()).pathname.startsWith("/ws/doc/")) return;
      socket.on("framesent", ({ payload }) =>
        frames.push({
          direction: "sent",
          payload: typeof payload === "string" ? payload : payload.toString("base64"),
        })
      );
      socket.on("framereceived", ({ payload }) =>
        frames.push({
          direction: "received",
          payload: typeof payload === "string" ? payload : payload.toString("base64"),
        })
      );
    });
    const record: Record<string, unknown> = {
      cell,
      batch: index,
      sources: batch.members.map(({ sources }) => sources),
      input: batch.tree,
    };
    const priority = await createPriority(
      { title: `R9 ${cell} batch ${index}`, owner: "alice", description: "R9 seed." },
      on
    );
    const priorityRecord: Record<string, unknown> = {};
    const documentRecord: Record<string, unknown> = {};
    record.priority = priorityRecord;
    record.document = documentRecord;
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
      priorityRecord.before = before;
      totals.priorityAttempted += batch.members.length;
      await editor.blur();
      const answer = await response;
      priorityRecord.answer = answer;
      const persisted = (await listPriorities({}, on)).priorities?.find(
        ({ id }) => id === priority.id
      );
      priorityRecord.persisted = persisted ?? null;
      const retained = await capture(editor);
      priorityRecord.retained = retained;
      const persistedShape =
        persisted?.description_tree === undefined
          ? undefined
          : (await capture(editor, undefined, persisted.description_tree)).shape;
      await page.reload();
      await expect
        .poll(() => editor.evaluate((dom) => window.__dispatchEditorHandles?.has(dom) ?? false))
        .toBe(true);
      const reloaded = await capture(editor);
      priorityRecord.reloaded = reloaded;
      const stages = {
        installed: differences(batch, before.original ?? batch.tree, before.shape),
        persisted: differences(batch, before.original ?? batch.tree, persistedShape),
        retained: differences(batch, before.original ?? batch.tree, retained.shape),
        reloaded: differences(batch, before.original ?? batch.tree, reloaded.shape),
      };
      record.priority = {
        before,
        answer,
        persisted,
        retained,
        reloaded,
        stages,
        history: await sql(
          `select coalesce(jsonb_agg(to_jsonb(e) order by id),'[]'::jsonb)::text from events e where payload->>'priority_id'='${priority.id}' or payload->>'id'='${priority.id}'`
        ),
      };
      const failures = Object.values(stages).flat();
      soft(failures, `${cell} batch ${index}: priority keeps every original member`).toEqual([]);
      soft(
        "status" in answer ? answer.status : undefined,
        `${cell} batch ${index}: priority save response`
      ).toBe(200);
      if ("status" in answer && answer.status === 200)
        totals.prioritySavedExactly +=
          batch.members.length - new Set(failures.map(({ member }) => member)).size;
    } catch (error) {
      record.priorityError = String(error);
      soft(String(error), `${cell} batch ${index}: priority save completes`).toBe("");
    }
    try {
      const issue = await createIssue(
        { project: "R9M", title: `R9 ${cell} batch ${index}`, spec: "R9 seed.", force: true },
        on
      );
      const id = issue.primary_artifact_id;
      record.documentVersionsBefore = await versions(id);
      await page.goto(`/issues/${issue.key}/spec`);
      const editor = documentEditor(page);
      await expect(connectedDot(page)).toHaveText("connected");
      await expect
        .poll(() => editor.evaluate((dom) => window.__dispatchEditorHandles?.has(dom) ?? false))
        .toBe(true);
      const before = await capture(editor, batch.tree);
      documentRecord.before = before;
      totals.documentAttempted += batch.members.length;
      await soft
        .poll(async () => (await getIssueArtifactText(issue.key, "spec", on)).markdown, {
          timeout: 10000,
        })
        .not.toBe("R9 seed.\n");
      await soft
        .poll(
          () =>
            sql(
              `select not exists(select 1 from doc_settlements_pending where artifact_id='${id}')`
            ),
          { timeout: 10000 }
        )
        .toBe("t");
      const persisted = await getIssueArtifactText(issue.key, "spec", on);
      documentRecord.persisted = persisted;
      const retained = await capture(editor);
      documentRecord.retained = retained;
      const persistedShape =
        persisted.markdown_tree === undefined
          ? undefined
          : (await capture(editor, undefined, persisted.markdown_tree)).shape;
      const afterVersions = await versions(id);
      documentRecord.versions = afterVersions;
      const answerFrames = [...frames];
      await page.reload();
      await expect
        .poll(() => editor.evaluate((dom) => window.__dispatchEditorHandles?.has(dom) ?? false))
        .toBe(true);
      const reloaded = await capture(editor);
      documentRecord.reloaded = reloaded;
      const stages = {
        installed: differences(batch, before.original ?? batch.tree, before.shape),
        persisted: differences(batch, before.original ?? batch.tree, persistedShape),
        retained: differences(batch, before.original ?? batch.tree, retained.shape),
        reloaded: differences(batch, before.original ?? batch.tree, reloaded.shape),
      };
      record.document = {
        before,
        responses: answerFrames,
        persisted,
        versions: afterVersions,
        retained,
        reloaded,
        stages,
      };
      const failures = Object.values(stages).flat();
      soft(failures, `${cell} batch ${index}: document keeps every original member`).toEqual([]);
      soft(
        Array.isArray(afterVersions) ? afterVersions.length : 0,
        `${cell} batch ${index}: a document version is stored`
      ).toBeGreaterThan(1);
      if (Array.isArray(afterVersions) && afterVersions.length > 1)
        totals.documentSavedExactly +=
          batch.members.length - new Set(failures.map(({ member }) => member)).size;
    } catch (error) {
      record.documentError = String(error);
      soft(String(error), `${cell} batch ${index}: document save completes`).toBe("");
    } finally {
      documentRecord.responses = [...frames];
      await test.info().attach(`r9-${cell.replace("/", "-")}-${index}`, {
        body: JSON.stringify(record),
        contentType: "application/json",
      });
      await page.close();
      await endPriority(priority.id, on);
    }
  }
  console.log(
    `R9-CELL ${JSON.stringify({ cell, archive_sha256: fixture.archive_sha256, ...totals })}`
  );
  await test.info().attach(`r9-${cell.replace("/", "-")}-counts`, {
    body: JSON.stringify(totals),
    contentType: "application/json",
  });
  expect(totals.prioritySavedExactly).toBe(fixture.members.length);
  expect(totals.documentSavedExactly).toBe(fixture.members.length);
}
