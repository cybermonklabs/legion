import { IS_MAC, keyText, listed } from "./key-text";
import { isStrictPrefix, type KeyCombo, parseChord, sameCombo } from "./keymap";
import {
  catalogueEntry,
  KEYMAP_ACTIONS,
  type KeymapActionId,
  keepsOwnKeys,
  keysOfAction,
  type PersonKeys,
} from "./keymap-catalogue";
import type { KeySurface } from "./keymap-catalogue-entry";
import { LINK_COPY_KEY, LINK_COPY_LABEL } from "./link-copy-key";

export type KeyVerdict =
  | { readonly kind: "accepted"; readonly notices: readonly string[] }
  | { readonly kind: "refused"; readonly message: string; readonly other?: KeymapActionId };

const PAGE_NAMES: Record<KeySurface, string> = {
  "agent-live": "the agent workspace",
  agents: "the Agents page",
  architecture: "the Architecture page",
  board: "the Board",
  document: "a document",
  global: "every page",
  inbox: "the Inbox",
  issue: "the issue page",
  "issue-both": "the issue page",
  "issue-outline": "the new issue page",
  margin: "every page but the new issue page",
  "project-list": "a project's lists",
  "project-page": "a project's pages",
  tree: "the Conversation tab's tree",
};

const DRAWN_TOGETHER: readonly (readonly [KeySurface, KeySurface])[] = [
  ["issue", "issue-both"],
  ["issue-outline", "issue-both"],
  ["issue", "document"],
  ["issue-outline", "document"],
  ["issue-both", "document"],
  ["project-page", "project-list"],
  ["project-page", "board"],
  ["project-page", "architecture"],
];

const EXCLUSIVE_BY_FOCUS: readonly (readonly [KeymapActionId, KeymapActionId])[] = [
  ["issue.approve", "issue.tree-answer"],
  ["inbox.ask-back", "inbox.snooze"],
  ["inbox.hand-on", "inbox.approve"],
  ["inbox.decline", "inbox.compose"],
  ["inbox.change-answer", "inbox.reply"],
  ["inbox.rewrite", "inbox.reply"],
  ["inbox.rewrite", "inbox.change-answer"],
  ["inbox.rewrite-with-instructions", "inbox.request-changes"],
  ["inbox.agree", "inbox.approve"],
  ["inbox.agree", "inbox.hand-on"],
  ["issue.tree-question", "global.quote"],
  ["tree.next-question", "global.quote"],
];

function exclusiveByFocus(one: KeymapActionId, two: KeymapActionId): boolean {
  return EXCLUSIVE_BY_FOCUS.some(
    ([first, second]) => (first === one && second === two) || (first === two && second === one)
  );
}

const ON_EVERY_PAGE_BUT: Partial<Record<KeySurface, readonly KeySurface[]>> = {
  global: [],
  margin: ["issue-outline"],
};

function drawnOnPageOf(shell: KeySurface, other: KeySurface): boolean {
  const but = ON_EVERY_PAGE_BUT[shell];
  return but !== undefined && !but.includes(other);
}

const ABOVE_WHILE_FOCUSED: Partial<Record<KeySurface, readonly KeySurface[]>> = {
  tree: ["issue", "issue-both"],
};

const RESERVED_KEYS: Record<string, true> = {
  ArrowDown: true,
  ArrowLeft: true,
  ArrowRight: true,
  ArrowUp: true,
  Enter: true,
  Escape: true,
  Space: true,
  Tab: true,
};

const BROWSER_KEYS: Record<string, true> = {
  l: true,
  n: true,
  q: true,
  r: true,
  t: true,
  tab: true,
  w: true,
};

function isReserved(combo: KeyCombo): boolean {
  if (combo.alt || combo.control || combo.meta || combo.mod) return false;
  return /^[0-9]$/.test(combo.key) || RESERVED_KEYS[combo.key] === true;
}

function isBrowsers(combo: KeyCombo): boolean {
  return (
    (combo.control || combo.meta || combo.mod) && BROWSER_KEYS[combo.key.toLowerCase()] === true
  );
}

const FIELD_KEYS: Record<string, true> = {
  ArrowDown: true,
  ArrowLeft: true,
  ArrowRight: true,
  ArrowUp: true,
  Backspace: true,
  Delete: true,
  End: true,
  Home: true,
  PageDown: true,
  PageUp: true,
  Space: true,
};

const FIELD_COMMAND_KEYS: Record<string, true> = {
  v: true,
  c: true,
  x: true,
  z: true,
  y: true,
  a: true,
  backspace: true,
  delete: true,
  arrowdown: true,
  arrowleft: true,
  arrowright: true,
  arrowup: true,
  home: true,
  end: true,
};

const MAC_FIELD_CONTROL_KEYS: Record<string, true> = {
  a: true,
  b: true,
  d: true,
  e: true,
  f: true,
  h: true,
  k: true,
  n: true,
  o: true,
  p: true,
  t: true,
  v: true,
  y: true,
};

const FIELD_COMMAND_LISTED = listed(
  [
    ...new Set(
      Object.keys(FIELD_COMMAND_KEYS).map((key) =>
        key.startsWith("arrow") ? "an arrow" : `${key.charAt(0).toUpperCase()}${key.slice(1)}`
      )
    ),
  ],
  "or"
);

const MAC_FIELD_CONTROL_LISTED = listed(
  Object.keys(MAC_FIELD_CONTROL_KEYS)
    .filter((key) => FIELD_COMMAND_KEYS[key] !== true && BROWSER_KEYS[key] !== true)
    .map((key) => key.toUpperCase()),
  "and"
);

function actsInField(combo: KeyCombo, isMac: boolean): boolean {
  if (combo.control || combo.meta || combo.mod) {
    const key = combo.key.toLowerCase();
    return (
      FIELD_COMMAND_KEYS[key] === true ||
      (isMac && combo.control && MAC_FIELD_CONTROL_KEYS[key] === true)
    );
  }
  return !combo.alt || combo.key.length === 1 || FIELD_KEYS[combo.key] === true;
}

function sameChord(a: readonly KeyCombo[], b: readonly KeyCombo[], isMac: boolean): boolean {
  return (
    a.length === b.length &&
    a.every((combo, index) => sameCombo(combo, b[index] as KeyCombo, isMac))
  );
}

const LINK_COPY_CHORD: readonly KeyCombo[] = parseChord(LINK_COPY_KEY);

const chords = new Map<string, readonly KeyCombo[] | null>();

function chordOf(key: string): readonly KeyCombo[] | null {
  const known = chords.get(key);
  if (known !== undefined) return known;
  let chord: readonly KeyCombo[] | null;
  try {
    chord = parseChord(key);
  } catch {
    chord = null;
  }
  chords.set(key, chord);
  return chord;
}

function refused(message: string, other?: KeymapActionId): KeyVerdict {
  return { kind: "refused", message, other };
}

export function refusalOf(
  action: KeymapActionId,
  keys: readonly string[],
  personKeys: PersonKeys,
  isMac: boolean = IS_MAC
): KeyVerdict {
  const entry = catalogueEntry(action);
  const named = (keys: string) => keyText(keys, isMac);
  if (keys.length > 0 && keepsOwnKeys(entry)) {
    return refused(`${entry.label} keeps its own keys.`);
  }
  const taken: { chord: readonly KeyCombo[]; key: string }[] = [];
  for (const key of keys) {
    const chord = chordOf(key);
    if (chord === null) return refused(`${named(key)} is not a key.`);
    if (action !== "document.open-link" && chord.some(({ alt, key }) => alt && key === "Enter")) {
      return refused(`${named(key)} opens the link at the caret.`, "document.open-link");
    }
    if (chord.some(isReserved)) {
      return refused(
        `${named(key)} is not free: the digits, the arrows, Enter, Escape, Tab and Space keep their own actions.`
      );
    }
    if (chord.some(isBrowsers)) return refused(`${named(key)} is the browser's own key.`);
    if (
      entry.inEditable === true &&
      !entry.keys.includes(key) &&
      chord.some((combo) => actsInField(combo, isMac))
    ) {
      const command = `${named("$mod")} or ${named(isMac ? "Control" : "Meta")}`;
      const macControl = isMac
        ? ` With ${named("Control")}, a Mac text field also uses ${MAC_FIELD_CONTROL_LISTED} to move the cursor and edit.`
        : "";
      return refused(
        `${named(key)} would be taken from every text field: ${entry.label} also works while you type, so its key needs ${command} with a key other than ${FIELD_COMMAND_LISTED}, or ${named("Alt")} with a key that types nothing, such as ${named("Alt+Enter")}.${macControl}`
      );
    }
    for (const earlier of taken) {
      if (sameChord(earlier.chord, chord, isMac)) return refused(`${named(key)} is listed twice.`);
      if (isStrictPrefix(earlier.chord, chord, isMac)) {
        return refused(
          `${named(earlier.key)} is the first press of ${named(key)}, both keys of ${entry.label}.`
        );
      }
      if (isStrictPrefix(chord, earlier.chord, isMac)) {
        return refused(
          `${named(key)} is the first press of ${named(earlier.key)}, both keys of ${entry.label}.`
        );
      }
    }
    taken.push({ chord, key });
  }

  const notices = new Set<string>();
  for (const other of KEYMAP_ACTIONS) {
    if (other === action) continue;
    const otherEntry = catalogueEntry(other);
    for (const otherKey of keysOfAction(other, personKeys)) {
      const otherChord = chordOf(otherKey);
      if (otherChord === null) continue;
      for (const { chord, key } of taken) {
        if (isStrictPrefix(chord, otherChord, isMac)) {
          return refused(
            `${named(key)} is the first press of ${named(otherKey)}, ${otherEntry.label}.`,
            other
          );
        }
        if (isStrictPrefix(otherChord, chord, isMac)) {
          return refused(
            `${named(otherKey)}, ${otherEntry.label}, is the first press of ${named(key)}.`,
            other
          );
        }
        if (!sameChord(chord, otherChord, isMac) || exclusiveByFocus(action, other)) continue;
        if (
          entry.surface === otherEntry.surface ||
          DRAWN_TOGETHER.some(
            ([one, two]) =>
              (one === entry.surface && two === otherEntry.surface) ||
              (one === otherEntry.surface && two === entry.surface)
          )
        ) {
          return refused(`${named(key)} is already the key of ${otherEntry.label}.`, other);
        }
        const [upper, lower] = ABOVE_WHILE_FOCUSED[entry.surface]?.includes(otherEntry.surface)
          ? [entry, otherEntry]
          : [otherEntry, entry];
        if (ABOVE_WHILE_FOCUSED[upper.surface]?.includes(lower.surface) === true) {
          const first = chord[0];
          const letter =
            first !== undefined &&
            /^[a-z]$/i.test(first.key) &&
            !first.alt &&
            !first.control &&
            !first.meta &&
            !first.mod;
          if (!letter) {
            notices.add(
              `${lower.label} does not work on ${PAGE_NAMES[upper.surface]} when ${upper.label} applies.`
            );
          }
          continue;
        }
        if (
          !drawnOnPageOf(entry.surface, otherEntry.surface) &&
          !drawnOnPageOf(otherEntry.surface, entry.surface)
        ) {
          continue;
        }
        const shell = entry.scope === "global";
        if (shell === (otherEntry.scope === "global")) {
          return refused(`${named(key)} is already the key of ${otherEntry.label}.`, other);
        }
        if (shell) {
          notices.add(`${entry.label} does not work on ${PAGE_NAMES[otherEntry.surface]}.`);
        } else {
          notices.add(`${otherEntry.label} does not work on ${PAGE_NAMES[entry.surface]}.`);
        }
      }
    }
  }
  for (const { chord, key } of taken) {
    if (isStrictPrefix(LINK_COPY_CHORD, chord, isMac)) {
      return refused(
        `${named(LINK_COPY_KEY)}, ${LINK_COPY_LABEL}, is the first press of ${named(key)}.`
      );
    }
  }
  return { kind: "accepted", notices: [...notices] };
}
