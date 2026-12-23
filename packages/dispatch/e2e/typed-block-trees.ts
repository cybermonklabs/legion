/** The trees the typed-block list rows compare: a document as the page's mounted editor holds it,
 *  as a process holds it (`readTree`, e2e/process-hooks.ts), and the parts of either a row reads,
 *  each read into one shape so the editor's tree, the stored one and one a server writer made can
 *  be compared. A shape keeps each element's name, its block id, a list item's `checked` and each
 *  text block's text; every other attribute is the renderer's, which no writer is held to. */
import { documentEditor } from "./editor";
import type { TreeNode } from "./process-hooks";
import { expect, type Locator, type Page } from "./test";

/** One element of a document: its name, its block id where it has one, whether a list item is a
 *  task and checked (null for an item that is no task), and a text block's text in place of its
 *  children. */
export interface Shape {
  readonly name: string;
  readonly id?: string;
  readonly checked?: boolean | null;
  readonly text?: string;
  readonly children: readonly Shape[];
}

/** The four types whose content may go past their paragraph-only base rule. */
export const CONTENT_SHAPE_TYPES: readonly string[] = [
  "requirement",
  "check",
  "plan_task",
  "reading",
];

/** The text of a Yjs text node, its embeds left out. */
function deltaText(node: TreeNode): string {
  return "name" in node
    ? ""
    : node.text.map(({ insert }) => (typeof insert === "string" ? insert : "")).join("");
}

/** `tree`, a document as a process holds it, read as shapes. An element whose children are all
 *  text is a text block. */
export function shapesOfTree(tree: readonly TreeNode[]): Shape[] {
  return tree.flatMap((node): Shape[] => {
    if (!("name" in node)) return [];
    const textBlock =
      node.children.length > 0 && node.children.every((child) => !("name" in child));
    const checked = node.attrs.checked;
    return [
      {
        children: textBlock ? [] : shapesOfTree(node.children),
        name: node.name,
        ...(typeof node.attrs.blockId === "string" ? { id: node.attrs.blockId } : {}),
        ...(node.name === "list_item"
          ? { checked: typeof checked === "boolean" ? checked : null }
          : {}),
        ...(textBlock || node.name === "paragraph"
          ? { text: node.children.map(deltaText).join("") }
          : {}),
      },
    ];
  });
}

/** The document the mounted editor `editor` holds, read as shapes: the page's document editor
 *  unless another mount's is named. */
export function editorShapes(editor: Locator): Promise<Shape[]> {
  return editor.evaluate((dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) throw new Error("the mounted editor has no handle");
    type Read = {
      name: string;
      id?: string;
      checked?: boolean | null;
      text?: string;
      children: Read[];
    };
    type Held = {
      type: { name: string };
      attrs: Record<string, unknown>;
      isTextblock: boolean;
      textContent: string;
      forEach(each: (child: Held) => void): void;
    };
    const read = (node: Held): Read => {
      const children: Read[] = [];
      if (!node.isTextblock) {
        node.forEach((child) => {
          children.push(read(child));
        });
      }
      const checked = node.attrs.checked;
      return {
        children,
        name: node.type.name,
        ...(typeof node.attrs.blockId === "string" ? { id: node.attrs.blockId } : {}),
        ...(node.type.name === "list_item"
          ? { checked: typeof checked === "boolean" ? checked : null }
          : {}),
        ...(node.isTextblock ? { text: node.textContent } : {}),
      };
    };
    const shapes: Read[] = [];
    (handle.view.state.doc as unknown as Held).forEach((child) => {
      shapes.push(read(child));
    });
    return shapes;
  });
}

/** The element of `shapes` whose block id is `id`, at any depth. */
export function shapeWithId(shapes: readonly Shape[], id: string): Shape | undefined {
  for (const shape of shapes) {
    if (shape.id === id) return shape;
    const inside = shapeWithId(shape.children, id);
    if (inside !== undefined) return inside;
  }
  return undefined;
}

/** The element of `shapes` whose block id is `id`, or a failure naming it. */
export function requireBlock(shapes: readonly Shape[], id: string, where: string): Shape {
  const found = shapeWithId(shapes, id);
  if (found === undefined) throw new Error(`${where} holds no block ${id}`);
  return found;
}

/** `shape` without block ids, which two documents made by the same steps never share. */
export function withoutIds(shape: Shape): Shape {
  const { id: _id, children, ...rest } = shape;
  return { ...rest, children: children.map(withoutIds) };
}

/** The text of `shape` and of every element under it, in document order. */
export function textOf(shape: Shape): string {
  return (shape.text ?? "") + shape.children.map(textOf).join("");
}

/** Each element of the four types in `shapes` that holds a child other than a paragraph, as
 *  `type#blockId`: widened content. */
export function widenedIn(shapes: readonly Shape[]): string[] {
  return shapes.flatMap((shape) => [
    ...(CONTENT_SHAPE_TYPES.includes(shape.name) &&
    shape.children.some((child) => child.name !== "paragraph")
      ? [`${shape.name}#${shape.id ?? "?"}`]
      : []),
    ...widenedIn(shape.children),
  ]);
}

/** The texts of the paragraphs `shape` holds as its own children, in order. */
export function paragraphTexts(shape: Shape): string[] {
  return shape.children.flatMap((child) => (child.name === "paragraph" ? [child.text ?? ""] : []));
}

/** One list `shape` holds as its own child: its kind and each item's text and `checked`. */
export interface ListRead {
  readonly list: string;
  readonly items: readonly { readonly text: string; readonly checked: boolean | null }[];
}

/** The lists `shape` holds as its own children, in order. */
export function listsIn(shape: Shape): ListRead[] {
  return shape.children.flatMap((child) =>
    child.name === "bullet_list" || child.name === "ordered_list"
      ? [
          {
            items: child.children.map((item) => ({
              checked: item.checked ?? null,
              text: textOf(item),
            })),
            list: child.name,
          },
        ]
      : []
  );
}

/** Each item of `lists` as `kind:checked:text`, for a row that looks for an item among them. */
export function itemsOfLists(lists: readonly ListRead[]): string[] {
  return lists.flatMap(({ list, items }) =>
    items.map(({ checked, text }) => `${list}:${String(checked)}:${text}`)
  );
}

/** The items of every list under `shape`, at any depth, each with the text of the item it is
 *  nested in (null for an item of an outermost list): the nesting a Tab or Shift-Tab moves. */
export function nestedItems(shape: Shape, parent: string | null = null): [string, string | null][] {
  return shape.children.flatMap((child): [string, string | null][] => {
    if (child.name !== "list_item") return nestedItems(child, parent);
    const own = child.children.find((part) => part.name === "paragraph")?.text ?? "";
    return [
      [own, parent],
      ...child.children.flatMap((part) =>
        part.name.endsWith("_list") ? nestedItems(part, own) : []
      ),
    ];
  });
}

/** Waits until `read` answers `shape`'s block `id` as `want`, read through `describe`: a store
 *  stores a page's edit a moment after the page made it. */
export async function expectBlockShape(
  read: () => Promise<readonly Shape[]>,
  id: string,
  want: Shape,
  describe: string
): Promise<void> {
  await expect
    .poll(
      async () => {
        const block = shapeWithId(await read(), id);
        return block === undefined ? undefined : withoutIds(block);
      },
      { message: describe, timeout: 30_000 }
    )
    .toEqual(withoutIds(want));
}

/** The document of `page`'s document editor, read as shapes (`editorShapes`). */
export function pageShapes(page: Page): Promise<Shape[]> {
  return editorShapes(documentEditor(page));
}
