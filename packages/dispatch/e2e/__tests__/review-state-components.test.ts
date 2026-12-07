import { describe, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join, relative, sep } from "node:path";
import { fileURLToPath } from "node:url";

import * as ts from "typescript";

import {
  type DialogTrigger,
  dialogTriggers,
  notReviewedPopups,
  type ReviewState,
  scannedRouteStates,
} from "../review-routes";

/**
 * R2: each dialog, menu, drawer, picker or disclosure a page draws is a review state of its
 * entry. The opener rows of the scan read the openers a page draws, but a popup whose opener
 * carries no mark, or which no seeded page draws, is one they never see. So this reads the class
 * from the source instead: every file under `web/src` that draws a popup, each of which a state
 * opens (its `opens`) or `notReviewedPopups` leaves out with a reason, as
 * `web/src/components/one-definition.test.ts` and `web/src/theme/no-raw-colors.test.ts` hold a
 * rule over every file of a class.
 *
 * A dialog a state opens is held to each of its triggers too (`dialogTriggers`): a button that
 * opens it carries `aria-haspopup="dialog"`, which the opener rows read, so a second trigger of a
 * dialog that loses its mark or its state fails here though the first trigger stays covered.
 */

const WEB_SRC = fileURLToPath(new URL("../../web/src/", import.meta.url));

/** The roles of a popup an attribute `role` names. */
const POPUP_ROLES: readonly string[] = ["dialog", "alertdialog", "listbox", "menu"];

/** The listbox assistant-ui's composer draws itself, which carries no `role` in our source. */
const TRIGGER_POPOVER = "ComposerPrimitive.Unstable_TriggerPopover";

/** The grid a picker's text field opens (`components/PickerGrid.tsx`), which a host draws by this
 *  tag: the component sets the grid's role, so the host's source carries none. */
const PICKER_GRID = "PickerGrid";

/** The marks that make a popup a dialog, which `dialogTriggers` holds to its triggers. */
const DIALOG_MARKS: readonly string[] = [
  'role="dialog"',
  'role="alertdialog"',
  "aria-modal",
  "<dialog>",
  'document.createElement("dialog")',
];

/** Words a file's text holds wherever `popupMarks` can find a mark in it: the attribute names
 *  `role` and `aria-modal`, the tag and the created element `dialog`, and the composer's popover
 *  and the picker grid by their tags. A file that holds none draws no popup, so it is not parsed. */
const POPUP_WORDS: readonly string[] = [
  "role",
  "aria-modal",
  "dialog",
  TRIGGER_POPOVER,
  PICKER_GRID,
];

/** The fewest words a reason takes: one shorter says too little for a reviewer to judge. */
const REASON_WORDS = 5;

/** Each source file under `dir`, by its path under `web/src`, but tests and their helpers. */
function sourceFiles(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return entry.name === "__tests__" ? [] : sourceFiles(path);
    const source = /\.tsx?$/u.test(entry.name) && !/\.test\.tsx?$/u.test(entry.name);
    return source ? [relative(WEB_SRC, path).split(sep).join("/")] : [];
  });
}

/** The text of `file`, a path under `web/src`; undefined where there is no such file. */
function sourceText(file: string): string | undefined {
  try {
    return readFileSync(join(WEB_SRC, file), "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
    throw error;
  }
}

/** The syntax tree of `text`, the source of `file`, a path under `web/src`. */
function parse(file: string, text: string): ts.SourceFile {
  const kind = file.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS;
  return ts.createSourceFile(join(WEB_SRC, file), text, ts.ScriptTarget.Latest, true, kind);
}

/** The trees of the files the triggers name, each parsed once however many triggers it draws.
 *  The scan of every file below keeps no tree, so it holds one at a time. */
const triggerTrees = new Map<string, ts.SourceFile | undefined>();

function syntaxOf(file: string): ts.SourceFile | undefined {
  if (!triggerTrees.has(file)) {
    const text = sourceText(file);
    triggerTrees.set(file, text === undefined ? undefined : parse(file, text));
  }
  return triggerTrees.get(file);
}

/** The text of each string literal in `node`, which a `role` whose value is chosen
 *  (`role={sheet ? "dialog" : undefined}`) holds as well as a plain one. */
function stringsIn(node: ts.Node | undefined): string[] {
  if (node === undefined) return [];
  if (ts.isStringLiteralLike(node)) return [node.text];
  const found: string[] = [];
  ts.forEachChild(node, (child) => {
    found.push(...stringsIn(child));
  });
  return found;
}

/** The popup marks `file` draws: a JSX attribute `role` of a popup role, an `aria-modal`, a
 *  `<dialog>` element, the composer's trigger popover or the shared picker grid in a `.tsx`
 *  file, and a `document.createElement("dialog")` call in a `.ts` file. */
function popupMarks(file: string, source: ts.SourceFile): ReadonlySet<string> {
  const jsx = file.endsWith(".tsx");
  const marks = new Set<string>();
  const visit = (node: ts.Node): void => {
    if (jsx && ts.isJsxAttribute(node)) {
      const name = node.name.getText(source);
      if (name === "aria-modal") marks.add("aria-modal");
      if (name === "role") {
        for (const role of stringsIn(node.initializer)) {
          if (POPUP_ROLES.includes(role)) marks.add(`role="${role}"`);
        }
      }
    }
    if (jsx && (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node))) {
      const tag = node.tagName.getText(source);
      if (tag === "dialog") marks.add("<dialog>");
      if (tag === TRIGGER_POPOVER || tag === PICKER_GRID) marks.add(tag);
    }
    if (
      !jsx &&
      ts.isCallExpression(node) &&
      node.expression.getText(source) === "document.createElement" &&
      stringsIn(node.arguments[0]).includes("dialog")
    ) {
      marks.add('document.createElement("dialog")');
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return marks;
}

/** Every file under `web/src` that draws a popup, with what it draws. */
const popups: ReadonlyMap<string, ReadonlySet<string>> = new Map(
  sourceFiles(WEB_SRC).flatMap((file) => {
    const text = sourceText(file);
    if (text === undefined || !POPUP_WORDS.some((word) => text.includes(word))) return [];
    const marks = popupMarks(file, parse(file, text));
    return marks.size === 0 ? [] : [[file, marks] as const];
  })
);

/** Each review state, by its `<entry>/<state>` key. */
const states: ReadonlyMap<string, ReviewState> = new Map(
  scannedRouteStates.flatMap((item) =>
    item.state === undefined ? [] : [[item.key, item.state] as const]
  )
);

/** Whether `opening` carries the attribute `name` with the literal `value`. */
function hasLiteralAttribute(
  opening: ts.JsxOpeningLikeElement,
  name: string,
  value: string,
  source: ts.SourceFile
): boolean {
  return opening.attributes.properties.some((property) => {
    if (!ts.isJsxAttribute(property) || property.name.getText(source) !== name) return false;
    const { initializer } = property;
    const literal =
      initializer !== undefined && ts.isJsxExpression(initializer)
        ? initializer.expression
        : initializer;
    return literal !== undefined && ts.isStringLiteral(literal) && literal.text === value;
  });
}

/** The text of `opening` with every JSX element nested inside its attributes (such as
 *  `<ControlRow trigger={<PanelTrigger …>}>`) taken out, so a trigger passed through a prop
 *  belongs only to its own element and not to the outer component's opening tag as well. */
function ownOpeningText(opening: ts.JsxOpeningLikeElement, source: ts.SourceFile): string {
  const nested: { readonly end: number; readonly start: number }[] = [];
  const collect = (node: ts.Node): void => {
    if (ts.isJsxElement(node) || ts.isJsxSelfClosingElement(node) || ts.isJsxFragment(node)) {
      nested.push({ end: node.getEnd(), start: node.getStart(source) });
      return;
    }
    ts.forEachChild(node, collect);
  };
  collect(opening.attributes);
  const start = opening.getStart(source);
  const end = opening.getEnd();
  if (nested.length === 0) return source.text.slice(start, end);
  let own = "";
  let cursor = start;
  for (const span of nested) {
    own += source.text.slice(cursor, span.start);
    cursor = span.end;
  }
  return own + source.text.slice(cursor, end);
}

/** The JSX elements of `source` whose own opening tag (nested JSX inside an attribute's value
 *  excluded) or own text holds `text`: a self-closing element's opening tag, and another's
 *  opening tag, text children and string-literal children. */
function elementsHolding(source: ts.SourceFile, text: string): ts.JsxOpeningLikeElement[] {
  const holders: ts.JsxOpeningLikeElement[] = [];
  const visit = (node: ts.Node): void => {
    if (ts.isJsxSelfClosingElement(node) && ownOpeningText(node, source).includes(text)) {
      holders.push(node);
    }
    if (ts.isJsxElement(node)) {
      const own = [
        ownOpeningText(node.openingElement, source),
        ...node.children.flatMap((child) =>
          ts.isJsxText(child)
            ? [child.getText(source)]
            : ts.isJsxExpression(child) &&
                child.expression !== undefined &&
                ts.isStringLiteralLike(child.expression)
              ? [child.expression.text]
              : []
        ),
      ];
      if (own.some((part) => part.includes(text))) holders.push(node.openingElement);
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return holders;
}

/** Whether an object literal inside `opening`'s attributes holds `text` and the property
 *  `"aria-haspopup": "dialog"`: a control bar's action, which a page hands to `ControlRow` as
 *  props (`main={{ … }}`) and `BarAction` draws as its button with that attribute. */
function actionObjectMarked(
  opening: ts.JsxOpeningLikeElement,
  text: string,
  source: ts.SourceFile
): boolean {
  let marked = false;
  const visit = (node: ts.Node): void => {
    if (
      ts.isObjectLiteralExpression(node) &&
      node.getText(source).includes(text) &&
      node.properties.some(
        (property) =>
          ts.isPropertyAssignment(property) &&
          ts.isStringLiteral(property.name) &&
          property.name.text === "aria-haspopup" &&
          ts.isStringLiteral(property.initializer) &&
          property.initializer.text === "dialog"
      )
    ) {
      marked = true;
    }
    ts.forEachChild(node, visit);
  };
  visit(opening.attributes);
  return marked;
}

/** Whether `opening` is a `ControlRow` whose `trigger` prop holds `text`: a page hands its control
 *  bar its **Filter** as that slot's props, and the bar draws the slot as a `PanelTrigger`. */
function rowTriggerHolds(
  opening: ts.JsxOpeningLikeElement,
  text: string,
  source: ts.SourceFile
): boolean {
  if (opening.tagName.getText(source) !== "ControlRow") return false;
  return opening.attributes.properties.some(
    (property) =>
      ts.isJsxAttribute(property) &&
      property.name.getText(source) === "trigger" &&
      property.getText(source).includes(text)
  );
}

/** What is wrong with the mark of `trigger`, a button or a submit: the one element of its file
 *  that holds its text carries `aria-haspopup="dialog"`, or is a `PanelTrigger`, whose own button
 *  carries it, or hands a control bar a slot that the bar draws marked: its `trigger`, a
 *  `PanelTrigger`, or an action that holds the text and the mark, which `BarAction` sets on its
 *  button. */
function markComplaints(label: string, trigger: DialogTrigger, source: ts.SourceFile): string[] {
  const holders = elementsHolding(source, trigger.text);
  const [element] = holders;
  if (holders.length !== 1 || element === undefined) {
    return [
      `${label}: ${holders.length} JSX elements of ${trigger.file} hold "${trigger.text}" in ` +
        "their opening tag or text, where one must",
    ];
  }
  const tag = element.tagName.getText(source);
  if (tag === "PanelTrigger" || hasLiteralAttribute(element, "aria-haspopup", "dialog", source)) {
    return [];
  }
  if (rowTriggerHolds(element, trigger.text, source)) {
    return controlRowTriggerMarked()
      ? []
      : [`${label}: components/ControlRow.tsx draws its trigger slot as no PanelTrigger`];
  }
  if (actionObjectMarked(element, trigger.text, source)) {
    return barActionMarked()
      ? []
      : [
          `${label}: its action carries "aria-haspopup": "dialog", which components/BarAction.tsx ` +
            "sets on no button",
        ];
  }
  const line = source.getLineAndCharacterOfPosition(element.getStart(source)).line + 1;
  return [`${label}: its <${tag}> at line ${line} carries no aria-haspopup="dialog"`];
}

/** Whether `file`, a path under `web/src`, draws a JSX element for which `drawn` holds. */
function drawsElement(
  file: string,
  drawn: (opening: ts.JsxOpeningLikeElement, source: ts.SourceFile) => boolean
): boolean {
  const source = syntaxOf(file);
  if (source === undefined) return false;
  let found = false;
  const visit = (node: ts.Node): void => {
    const opening = ts.isJsxElement(node)
      ? node.openingElement
      : ts.isJsxSelfClosingElement(node)
        ? node
        : undefined;
    if (opening !== undefined && drawn(opening, source)) found = true;
    ts.forEachChild(node, visit);
  };
  visit(source);
  return found;
}

/** Whether `components/BarAction.tsx` draws a bar action's button with an `aria-haspopup`
 *  attribute, which is why an action that carries the mark counts as a marked trigger. */
function barActionMarked(): boolean {
  return drawsElement(
    "components/BarAction.tsx",
    (opening, source) =>
      opening.tagName.getText(source) === "button" &&
      opening.attributes.properties.some(
        (property) =>
          ts.isJsxAttribute(property) && property.name.getText(source) === "aria-haspopup"
      )
  );
}

/** Whether `components/ControlRow.tsx` draws its trigger slot as a `PanelTrigger` that spreads the
 *  slot's props, which is why a `ControlRow`'s `trigger` counts as a marked trigger. */
function controlRowTriggerMarked(): boolean {
  return drawsElement(
    "components/ControlRow.tsx",
    (opening, source) =>
      opening.tagName.getText(source) === "PanelTrigger" &&
      opening.attributes.properties.some(
        (property) =>
          ts.isJsxSpreadAttribute(property) && property.expression.getText(source) === "trigger"
      )
  );
}

/** Whether `components/PanelTrigger.tsx` draws its button with `aria-haspopup="dialog"`, which is
 *  why a `PanelTrigger` element counts as a marked trigger. */
function panelTriggerMarked(): boolean {
  return drawsElement(
    "components/PanelTrigger.tsx",
    (opening, source) =>
      opening.tagName.getText(source) === "button" &&
      hasLiteralAttribute(opening, "aria-haspopup", "dialog", source)
  );
}

/** What is wrong with the states' `opens` and with `notReviewedPopups`: each popup file is opened
 *  by a state or left out with a reason, and each name in either is a popup file. */
function popupComplaints(): string[] {
  const complaints: string[] = [];
  const openedBy = new Map<string, string[]>();
  for (const [key, state] of states) {
    if (!Array.isArray(state.opens)) {
      complaints.push(`${key} names no list of the popups it opens (opens)`);
      continue;
    }
    for (const file of state.opens) openedBy.set(file, [...(openedBy.get(file) ?? []), key]);
  }
  for (const [file, marks] of popups) {
    const by = openedBy.get(file);
    const reason = notReviewedPopups[file];
    if (by === undefined && reason === undefined) {
      complaints.push(
        `${file} draws ${[...marks].join(", ")}, and no state opens it nor does ` +
          "notReviewedPopups leave it out"
      );
    } else if (by !== undefined && reason !== undefined) {
      complaints.push(`${file} is opened by ${by.join(", ")} and left out by notReviewedPopups`);
    }
  }
  for (const [file, reason] of Object.entries(notReviewedPopups)) {
    if (!popups.has(file)) {
      complaints.push(`notReviewedPopups leaves out ${file}, which draws no popup`);
    } else if (reason.split(/\s+/u).filter((word) => word !== "").length < REASON_WORDS) {
      complaints.push(`notReviewedPopups leaves out ${file} in under five words: "${reason}"`);
    }
  }
  for (const [file, by] of openedBy) {
    if (!popups.has(file)) complaints.push(`${by.join(", ")} opens ${file}, which draws no popup`);
  }
  return complaints;
}

/** What is wrong with `dialogTriggers`: each entry's text is in its file, a button or a submit
 *  carries the mark, each of its states opens its dialog and presses it as its kind allows, an
 *  entry that is not a pressed button says why, and each dialog a state opens has an entry. */
function triggerComplaints(): string[] {
  const complaints = panelTriggerMarked()
    ? []
    : [
        'components/PanelTrigger.tsx draws no button with aria-haspopup="dialog", so a ' +
          "PanelTrigger is no marked trigger",
      ];
  for (const trigger of dialogTriggers) {
    const label = `the trigger "${trigger.text}" of ${trigger.dialog} in ${trigger.file}`;
    const pressable = trigger.kind === "button" || trigger.kind === "submit";
    const source = syntaxOf(trigger.file);
    if (source === undefined) {
      complaints.push(`${label}: ${trigger.file} is no file under web/src`);
    } else if (!source.text.includes(trigger.text)) {
      complaints.push(`${label}: ${trigger.file} does not hold "${trigger.text}", a stale entry`);
    } else if (pressable) {
      complaints.push(...markComplaints(label, trigger, source));
    }
    for (const key of trigger.states) {
      const state = states.get(key);
      if (state === undefined) {
        complaints.push(`${label}: names ${key}, which is no state of scannedRouteStates`);
        continue;
      }
      if (!Array.isArray(state.opens) || !state.opens.includes(trigger.dialog)) {
        complaints.push(`${label}: ${key} does not name ${trigger.dialog} in its opens`);
      }
      if (trigger.presses && pressable && state.trigger === undefined) {
        complaints.push(`${label}: ${key} presses this ${trigger.kind} and names no trigger`);
      }
      if (trigger.presses && !pressable && state.trigger !== undefined) {
        complaints.push(
          `${label}: ${key} presses this ${trigger.kind}, which carries no mark, and names a trigger`
        );
      }
    }
    if (!(pressable && trigger.presses) && (trigger.reason ?? "").trim() === "") {
      complaints.push(`${label}: a ${trigger.kind} that is not a pressed button gives no reason`);
    }
  }
  for (const [dialog, marks] of popups) {
    if (![...marks].some((mark) => DIALOG_MARKS.includes(mark))) continue;
    const by = [...states]
      .filter(([, state]) => Array.isArray(state.opens) && state.opens.includes(dialog))
      .map(([key]) => key);
    if (by.length > 0 && !dialogTriggers.some((trigger) => trigger.dialog === dialog)) {
      complaints.push(
        `${dialog} is opened by ${by.join(", ")}, and dialogTriggers lists no trigger of it`
      );
    }
  }
  return complaints;
}

describe("the popup components the review states open", () => {
  test("every popup component is opened by a state or left out with a reason", () => {
    // What decides the read's scope: each of its four reads finds a file, so a read that
    // matches nothing cannot pass for a source that draws no popup.
    const marks = new Set([...popups.values()].flatMap((found) => [...found]));
    expect({
      createsDialog: marks.has('document.createElement("dialog")'),
      drawsJsxPopup: [...marks].some((mark) => mark.startsWith("role=") || mark === "aria-modal"),
      drawsPickerGrid: marks.has(PICKER_GRID),
      drawsTriggerPopover: marks.has(TRIGGER_POPOVER),
    }).toEqual({
      createsDialog: true,
      drawsJsxPopup: true,
      drawsPickerGrid: true,
      drawsTriggerPopover: true,
    });
    expect([...popupComplaints(), ...triggerComplaints()]).toEqual([]);
  });
});
