/** Stored-version reads, quote edits and published writes of the task-form fixtures. */
import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import {
  createIssue,
  createIssueArtifact,
  createProject,
  documentBase,
  editArtifact,
  getArtifactText,
  getArtifactVersion,
} from "../api";
import { sql } from "../psql";
import { sqlLiteral } from "../seed";
import { expect } from "../test";
import { readStored, storedForRecord } from "../witness/shadow";
import {
  askControlName,
  at,
  type Entry,
  expectFormReading,
  type Node,
  nearNames,
  text,
  trees,
  walk,
  withoutIds,
} from "./readings";
import { checked, type RowRecord } from "./record";

interface Refusal {
  refused: string;
  code: string;
  error: string;
  status: number;
}
/** A caller's text refusal is an answer to record; transport and server faults still fail. */
export async function answered<T>(
  send: () => Promise<T>,
  statuses: readonly number[] = [400, 409, 422]
): Promise<T | Refusal> {
  try {
    return await send();
  } catch (error) {
    if (!(error instanceof Error)) throw error;
    const match = /failed: ([45]\d{2})\s+([\s\S]+)$/.exec(error.message);
    if (match === null || !statuses.includes(Number(match[1]))) throw error;
    const body: unknown = JSON.parse(match[2]);
    if (
      body === null ||
      typeof body !== "object" ||
      !("code" in body) ||
      typeof body.code !== "string" ||
      !("error" in body) ||
      typeof body.error !== "string"
    ) {
      throw error;
    }
    return {
      code: body.code,
      error: body.error,
      refused: error.message,
      status: Number(match[1]),
    };
  }
}

/** Read the physical version rows as well as the API answer, never the fixture writer's input. */
export async function storedRows(
  id: string
): Promise<{ count: number; number: number; markdown: string }> {
  return JSON.parse(
    await sql(`
    select json_build_object('count', count(*), 'number', max(number), 'markdown',
      (array_agg(markdown order by number desc))[1])
    from artifact_versions where artifact_id = ${sqlLiteral(id)}
  `)
  );
}

/** Replay the same durable Yjs history the server loads; release this read's scratch document. */
export async function durableReading(id: string) {
  const stored = await readStored(id);
  try {
    return storedForRecord(stored);
  } finally {
    stored.doc.destroy();
  }
}

/** The hook's tree update arms settlement (docs/testhooks.go:224-238; websocket.go:929-960).
 *  Settlement opens the ask row and applies keptAskState (ask_blocks.go:960-999;
 *  ask_roll_window.go:111-115), removing the written open state, not the registry's open state
 *  (ask_text.go:281-297). A refused edit returns before versioning or commit
 *  (api/artifacts.go:2120-2129,2192-2203), so its response cannot own this background version. */
export async function awaitAskReconciliation(
  id: string,
  entry: Entry,
  seededNumber: number,
  record: RowRecord
): Promise<void> {
  expect(seededNumber, "the hook appended the fixture after the empty version").toBe(2);
  const seed = await getArtifactVersion(id, 2, trees);
  const asks: Node[] = [];
  walk(entry.pm_json, (node) => {
    if (node.type === "ask") asks.push(node);
  });
  expect(asks).toHaveLength(1);
  const blockId = asks[0].attrs?.blockId;
  if (typeof blockId !== "string") throw new Error("the ask control has no source block id");
  expect(asks[0].attrs?.state).toBe("open");
  expect(seed.markdown).toBe(entry.markdown);
  const markdown = entry.markdown.replace(' state="open"', "");
  expect(markdown, "the fixture carries the historical open state").not.toBe(entry.markdown);
  const expectedTree = structuredClone(seed.markdown_tree as Node);
  walk(expectedTree, (node) => {
    if (node.type !== "ask") return;
    expect(node.attrs?.state).toBe("open");
    if (node.attrs !== undefined) delete node.attrs.state;
  });
  const expectedRows = { count: 3, markdown, number: 3 };
  const expectedRegistry = [{ block_id: blockId, state: "open" }];
  const reconciliation: Record<string, unknown> = {
    input_markdown: entry.markdown,
    seeded_version: seed,
    expected_rows: expectedRows,
    expected_registry: expectedRegistry,
  };
  record.reads.ask_reconciliation = reconciliation;
  await expect
    .poll(async () => {
      const live = await getArtifactText(id, trees);
      const rows = await storedRows(id);
      reconciliation.live = live;
      reconciliation.version_rows = rows;
      return { ...rows, asks: live.asks };
    })
    .toEqual({ ...expectedRows, asks: expectedRegistry });
  const registered = await getArtifactVersion(id, 3, trees);
  const durable = await durableReading(id);
  reconciliation.reconciled_version = registered;
  reconciliation.reconciled_durable = durable;
  expect(registered.markdown).toBe(markdown);
  const reconciled = registered.markdown_tree as Node;
  expect(withoutIds(reconciled)).toEqual(withoutIds(expectedTree));
  const ids = reconciledIds(expectedTree, reconciled, blockId);
  expect(ids.reconciled).toEqual(ids.expected);
  expectFormReading(durable.tree, entry);
}

/** Each block's id in the reconciled version beside the one the seeded version's same block
 *  makes it expect, the two trees being equal without their ids: the ask keeps the id its
 *  markdown wrote; each block that holds it changed when the ask lost its state, so it takes a
 *  derived id other than its seeded one, read here as "derived anew" (spec R2 binds only a block
 *  unchanged between the versions); every other block is unchanged and keeps its seeded id. */
function reconciledIds(
  seeded: Node,
  reconciled: Node,
  ask: string
): { expected: string[]; reconciled: string[] } {
  let askPath: number[] | undefined;
  walk(seeded, (node, path) => {
    if (node.type === "ask") askPath = path;
  });
  if (askPath === undefined) throw new Error("the seeded version holds no ask");
  const holder = askPath;
  const expected: string[] = [];
  const found: string[] = [];
  walk(seeded, (node, path) => {
    const before = node.attrs?.blockId;
    const after = at(reconciled, path).attrs?.blockId;
    if (before === undefined && after === undefined) return;
    const place = `${path.join(".")} ${node.type}`;
    const holds =
      path.length < holder.length && path.every((index, depth) => holder[depth] === index);
    if (node.type === "ask") expected.push(`${place} ${ask}`);
    else expected.push(`${place} ${holds ? "derived anew" : String(before)}`);
    const anew = holds && typeof after === "string" && after !== before;
    found.push(`${place} ${anew ? "derived anew" : String(after)}`);
  });
  return { expected, reconciled: found };
}

interface TaskBoxQuote {
  /** The list item the quote names, whose first block is a paragraph. */
  chosen?: { node: Node; path: number[]; prefix: string };
  /** The words of the chosen item's first paragraph. */
  first: string;
  positive: boolean;
  /** The quote, absent where a refused quote has nothing to name (unquotable): no box quote can
   *  select the item then, under any reading of it. */
  quote?: string;
  /** What a refused task form's quote names where its first paragraph holds only the comment. */
  quoted?: string;
  /** Why a refused quote is absent: the record's label and reason. */
  unquotable?: { label: string; reason: string };
  selected: boolean;
  word: string;
  withText: string;
}

/** A block's text as the quote finder reads it (pmdoc's buildFlattenedText): its text nodes in
 *  order, one space where an atom or a hard break stands between two of them, and nothing for an
 *  `html` node, whose value the finder never matches. */
function finderText(block: Node): string {
  let out = "";
  let gap = false;
  const visit = (node: Node): void => {
    if (node.type === "text") {
      if (gap && out !== "") out += " ";
      out += node.text ?? "";
      gap = false;
      return;
    }
    if (node.content === undefined) {
      gap = true;
      return;
    }
    for (const child of node.content) visit(child);
  };
  visit(block);
  return out;
}

/** A row's task-box quote. A quote that must select names a task by its words, or a plain item by
 *  its literal box. A quote that must be refused names, after a box, the text the finder reads in
 *  the chosen item's first paragraph: the finder matches a box quote only inside a list item's first
 *  paragraph (listItemQuoteMatches), so only a reading of that item as a task could select it. A
 *  plain item whose first paragraph holds no text the finder reads, and a document with no list
 *  item, have no quote: no box quote can select either. A task form's first paragraph holds only
 *  the comment, whose value the finder never matches, so its quote names the text of the first block
 *  after it that holds any: only a reading that put that block's text in the task's first paragraph
 *  could select it. Where no block holds any, it has no quote. A task's box is its state, not
 *  text, so a box that text holds is literal and stays in it, after the selector the finder takes
 *  the quote's first box as. The text stops before its first backtick or `**`, which the finder
 *  reads as an inline delimiter and, left open, refuses the quote for (pmdoc's
 *  UnbalancedInlineMark) rather than miss it. */
export function taskBoxQuote(entry: Entry): TaskBoxQuote {
  const candidates: { node: Node; path: number[]; prefix: string }[] = [];
  // Every node in document order, with the finder's text of each.
  const order: { node: Node; text: string }[] = [];
  walk(entry.pm_json, (node, path) => {
    if (node.type === "list_item" && node.content?.[0]?.type === "paragraph") {
      candidates.push({
        node,
        path,
        prefix: at(entry.pm_json, path.slice(0, -1)).type === "ordered_list" ? "1. " : "- ",
      });
    }
    const inline = node.content?.some(({ type }) => type === "text" || type === "html") ?? false;
    order.push({ node, text: inline ? finderText(node) : "" });
  });
  const recordedMiss =
    entry.name.includes("noblank-ordered") ||
    entry.name.includes("noblank-empty-ordered") ||
    entry.name === "inline-two-spaces";
  const positive = candidates.find(({ node }) => {
    const first = text(at(node, [0]));
    return (
      typeof node.attrs?.checked === "boolean" &&
      first !== "" &&
      first.trim() === first &&
      !recordedMiss
    );
  });
  const literal =
    nearNames.has(entry.name) && entry.name !== "inline-escaped-box"
      ? undefined
      : candidates.find(
          ({ node }) => node.attrs?.checked == null && /^\[[ xX]\]/.test(text(at(node, [0])))
        );
  const chosen = positive ?? literal ?? candidates[0];
  const prefix = chosen?.prefix ?? "- ";
  const first = chosen === undefined ? "" : text(at(chosen.node, [0]));
  const isTask = typeof chosen?.node.attrs?.checked === "boolean";
  const box = chosen?.node.attrs?.checked === false ? "[ ]" : "[x]";
  let own = chosen === undefined ? "" : finderText(at(chosen.node, [0]));
  let nextBlock = false;
  if (own === "" && chosen !== undefined && isTask) {
    const opening = order.findIndex(({ node }) => node === at(chosen.node, [0]));
    own = order.slice(opening + 1).find(({ text }) => text !== "")?.text ?? "";
    nextBlock = own !== "";
  }
  const word = `TASKFORM_${entry.name.replaceAll(/[^A-Za-z0-9]/g, "_")}`;
  const selected = positive !== undefined || literal !== undefined;
  const delimiter = selected ? -1 : own.search(/`|\*\*/);
  if (delimiter >= 0) {
    own = own.slice(0, delimiter);
    if (own.trim() === "") {
      throw new Error(`${entry.name}: the refused quote's text opens with a delimiter`);
    }
  }
  // A measured miss quotes its item's text as written, which the grammar cannot write at the
  // start of a paragraph (TestTaskBoxQuotesAgree's taskBoxQuoteMisses).
  let quote: string | undefined = `${prefix}${box} ${own}`;
  let unquotable: { label: string; reason: string } | undefined;
  if (!selected && !recordedMiss) {
    own = own.trimEnd();
    quote = own === "" ? undefined : `${prefix}${box} ${own}`;
    if (quote === undefined) unquotable = unquotableReason(chosen, isTask, order);
  }
  if (positive === undefined && literal !== undefined) quote = `${prefix}${first.slice(0, 3)}`;
  const withText = selected ? `${prefix}${isTask ? `${box} ` : ""}${word}` : word;
  return {
    chosen,
    first,
    positive: positive !== undefined,
    quote,
    quoted:
      quote !== undefined && nextBlock && !selected
        ? "the text of the first block after the task form's first paragraph, which holds only the comment: only a reading that put that block's text in the task's first paragraph could select it"
        : undefined,
    selected,
    unquotable,
    word,
    withText,
  };
}

/** Why a refused row has no quote: the label and reason its record names. */
function unquotableReason(
  chosen: { node: Node } | undefined,
  isTask: boolean,
  order: readonly { text: string }[]
): { label: string; reason: string } {
  const unmatched = "(it never matches an html node's value)";
  if (chosen === undefined && order.every(({ text }) => text === "")) {
    return {
      label: "no finder text to quote",
      reason: `the document holds no list item and no text the quote finder reads ${unmatched}, so no box quote can select anything, and no FIND is sent`,
    };
  }
  if (chosen === undefined) {
    return {
      label: "no list item to quote",
      reason:
        "the document holds no list item, and the quote finder matches a box quote only inside a list item's first paragraph (pmdoc's listItemQuoteMatches), so no box quote can select anything, and no FIND is sent",
    };
  }
  return {
    label: "no finder text to quote",
    reason: isTask
      ? `the task's first paragraph and every block after it hold no text the quote finder reads ${unmatched}, so no box quote can select the task under any classification, and no FIND is sent`
      : `the item's first paragraph holds no text the quote finder reads ${unmatched}, and the finder matches a box quote only inside a list item's first paragraph (pmdoc's listItemQuoteMatches), so no box quote can select it under any classification, and no FIND is sent`,
  };
}

/** A quote edit is real: either one new version changes just its selected first paragraph,
 *  or a refusal leaves both the version rows and the live reading unchanged. */
export async function taskBoxReading(id: string, entry: Entry, record: RowRecord): Promise<void> {
  const before = await getArtifactText(id, trees);
  const rows = await storedRows(id);
  const beforeVersion = await getArtifactVersion(id, rows.number, trees);
  const beforeDurable = await durableReading(id);
  const tree = before.markdown_tree as Node;
  expectFormReading(tree, entry);
  const { chosen, first, positive, quote, quoted, selected, unquotable, word, withText } =
    taskBoxQuote(entry);
  if (quote === undefined) {
    record.reads.task_box = {
      before,
      before_durable: beforeDurable,
      before_version: beforeVersion,
      not_applicable: unquotable?.label,
      reason: unquotable?.reason,
      selected,
    };
    return;
  }
  const answer = await answered(
    () =>
      editArtifact(id, {
        ops: [{ find: quote, occurrence: 0, op: "replace", with: withText }],
      }),
    [400, 404, 409, 422]
  );
  const after = await getArtifactText(id, trees);
  const stored = await storedRows(id);
  const version = await getArtifactVersion(id, stored.number, trees);
  const durable = await durableReading(id);
  record.reads.task_box = {
    method: "POST",
    route: `/api/v1/artifacts/${id}/edits`,
    after,
    answer,
    before,
    before_durable: beforeDurable,
    before_version: beforeVersion,
    quote,
    quoted,
    selected,
    stored,
    stored_tree: durable,
    stored_version: version,
    with: withText,
  };
  if (!selected) {
    expect(answer).toHaveProperty("refused");
    if (!("refused" in answer)) throw new Error("the expected edit refusal was accepted");
    expect(answer.code).toBe("TARGET_NOT_FOUND");
    expect(answer.status).toBe(404);
    expect(answer.error).toContain(`quote ${JSON.stringify(quote)} not found`);
    expect(stored).toEqual(rows);
    expect(after.markdown_tree).toEqual(before.markdown_tree);
    expect(version.markdown_tree).toEqual(beforeVersion.markdown_tree);
    expect(durable.tree).toEqual(beforeDurable.tree);
  } else {
    expect(answer).not.toHaveProperty("refused");
    if (isRefusal(answer)) throw new Error(answer.refused);
    expect(answer.applied).toBe(1);
    expect(answer.changed).toBe(true);
    expect(answer.version?.number).toBe(rows.number + 1);
    expect(stored.count).toBe(rows.count + 1);
    expect(stored.number).toBe(rows.number + 1);
    if (chosen === undefined) throw new Error("a positive box quote has no expected item");
    const changed = (root: Node): Node => {
      const expected = structuredClone(root);
      const item = at(expected, chosen.path);
      const paragraph = at(item, [0]);
      // structuredClone made these arrays the row's own; only their types remain readonly.
      const children = item.content as Node[];
      children[0] = {
        ...paragraph,
        content: positive
          ? [{ text: word, type: "text" }]
          : paragraph.content?.map((child, index) =>
              index === 0 ? { ...child, text: word + (child.text ?? "").slice(3) } : child
            ),
      };
      return expected;
    };
    expect(withoutIds(after.markdown_tree as Node)).toEqual(withoutIds(changed(tree)));
    expect(withoutIds(version.markdown_tree as Node)).toEqual(withoutIds(changed(tree)));
    expect(durable.tree).toEqual(changed(beforeDurable.tree));
    if (entry.name === askControlName) {
      const markdown = entry.markdown.replace(' state="open"', "").replace(first, word);
      expect(rows).toEqual({
        count: 3,
        markdown: entry.markdown.replace(' state="open"', ""),
        number: 3,
      });
      expect(stored).toEqual({ count: 4, markdown, number: 4 });
      expect(answer.version?.number).toBe(4);
      expect(version.markdown).toBe(markdown);
      expect(after.markdown).toBe(markdown);
    }
  }
  expect(after.asks).toEqual(before.asks);
}

export function isRefusal(answer: unknown): answer is Refusal {
  return answer !== null && typeof answer === "object" && "refused" in answer;
}

const POINTER =
  /dispatch:\/\/(([A-Z][A-Z0-9]*)-(\d+))\/artifact\/([a-z0-9-]+)-md#b-([A-Za-z0-9-]+)/g;

/** Makes, in the database the row's group shares, what a block pointer of `markdown` names
 *  (`serves`, `needs`): its issue, and in it the document `<name>.md` holding a requirement block
 *  of each id the pointers name. A published write refuses a pointer whose target no document
 *  holds, or whose target sits outside the writing issue and the issues above it, so each issue
 *  the row writes under is made a child of the one issue returned here. Returns no issue for no
 *  pointer. Only two fixtures name a pointer, and they fall in different groups. */
export async function makePointerTargets(
  markdown: string
): Promise<{ issue?: string; pointers: string[] }> {
  const ids = new Map<string, Set<string>>();
  for (const [, key, , , name, id] of markdown.matchAll(POINTER)) {
    const address = `${key}/${name}`;
    ids.set(address, (ids.get(address) ?? new Set<string>()).add(id));
  }
  const keys = new Set([...ids.keys()].map((address) => address.split("/")[0]));
  if (keys.size > 1) throw new Error(`pointers name blocks of ${keys.size} issues, not one`);
  const [key] = keys;
  if (key === undefined) return { pointers: [] };
  const [project, number] = key.split("-");
  await createProject({ key: project, name: project });
  for (let made = 0; made < Number(number); made++) {
    const issue = await createIssue({ force: true, project, title: `Pointer target ${key}` });
    if (issue.key === key) break;
  }
  for (const [address, blocks] of ids) {
    const content = [...blocks].map(
      (id) => `:::requirement{#${id}}\nA block a pointer names.\n:::\n`
    );
    await createIssueArtifact(key, {
      content: content.join("\n"),
      name: `${address.split("/")[1]}.md`,
    });
  }
  return { issue: key, pointers: [...markdown.matchAll(POINTER)].map((match) => match[0]) };
}

/** The five published writes of `entry`, under `issueKey`; `parent` is the issue the fixture's
 *  block pointers name, which the issue-spec write's new issue is made under. */
export async function publishedWrites(
  entry: Entry,
  issueKey: string,
  record: RowRecord,
  stagedTypes: readonly string[],
  parent: string | undefined
): Promise<void> {
  const accept = async <T>(
    name: string,
    send: () => Promise<T>,
    artifact: (answer: T) => string
  ): Promise<void> => {
    await checked(record, `write:${name}`, async () => {
      const answer = await answered(send);
      record.published_writes[name] = { answer };
      if (stagedTypes.length > 0) {
        expect(isRefusal(answer), "a new document cannot create the staged type").toBe(true);
        if (!isRefusal(answer)) throw new Error("the staged-type write was accepted");
        expect(answer.error).toContain(
          `this Dispatch build reads typed block "${stagedTypes[0]}" but cannot write it yet. `
        );
        expect(answer.error).toMatch(
          /Remove it from your markdown, or write it again once Dispatch serves block schema version \d+, the version that creates it/
        );
        return;
      }
      if (isRefusal(answer)) throw new Error(answer.refused);
      const id = artifact(answer as T);
      const live = await getArtifactText(id, trees);
      const stored = await storedRows(id);
      const version = await getArtifactVersion(id, stored.number, trees);
      const durable = await durableReading(id);
      record.published_writes[name] = { answer, live, stored, stored_tree: durable, version };
      expectFormReading(live.markdown_tree as Node, entry);
      expectFormReading(version.markdown_tree as Node, entry);
      expectFormReading(durable.tree, entry);
    });
  };
  await accept(
    "issue-spec",
    () =>
      createIssue({
        force: true,
        parent,
        project: "FORM",
        spec: entry.markdown,
        title: `Published ${entry.name}`,
      }),
    (answer) => answer.primary_artifact_id
  );
  await accept(
    "upload",
    () => createIssueArtifact(issueKey, { content: entry.markdown, name: "upload.md" }),
    (answer) => answer.artifact.id
  );
  const replacement = await createIssueArtifact(issueKey, {
    content: fixture("paragraphs").markdown,
    name: "replacement.md",
  });
  await accept(
    "replacement",
    async () =>
      createIssueArtifact(issueKey, {
        content: entry.markdown,
        name: "replacement.md",
        precondition: await documentBase(replacement.artifact.id),
      }),
    (answer) => answer.artifact.id
  );
  const inserted = await createIssueArtifact(issueKey, { content: "", name: "insert.md" });
  await accept(
    "insert",
    () =>
      editArtifact(inserted.artifact.id, {
        ops: [{ after: "end", markdown: entry.markdown, op: "insert" }],
      }),
    () => inserted.artifact.id
  );
  const anchor = fixture("escapes");
  const replaced = await createIssueArtifact(issueKey, {
    content: anchor.markdown,
    name: "replace.md",
  });
  // This fixture is one paragraph, so the replacement writes the whole document's new blocks.
  await accept(
    "replace",
    () =>
      editArtifact(replaced.artifact.id, {
        ops: [{ find: text(anchor.pm_json), op: "replace", with: entry.markdown }],
      }),
    () => replaced.artifact.id
  );
}
