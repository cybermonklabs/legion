import { IS_MAC, isStrictPrefix, type KeyCombo, keyTokens, parseChord, sameCombo } from "./keymap";
import { KEYMAP_CATALOGUE, LINK_COPY_KEY, LINK_COPY_LABEL } from "./keymap-catalogue";
import type { CatalogueEntry, KeySurface } from "./keymap-entry";
import { PAGE_KEYS, type PageKey } from "./keymap-table-keys";

export interface KeyNotice {
  readonly action: string;
  readonly place: string;
}

export type KeyVerdict =
  | { readonly kind: "accepted"; readonly notices: readonly KeyNotice[] }
  | { readonly kind: "refused"; readonly message: string; readonly other?: string };

export type RefusalCatalogue = Readonly<Record<string, CatalogueEntry>>;

type HeldKeys = Readonly<Partial<Record<string, readonly string[]>>>;

const PAGE_PLACES: Record<KeySurface, string> = {
  "agent-live": "in the agent workspace",
  agents: "on the Agents page",
  answers: "in Answered by you",
  architecture: "on the Architecture page",
  ask: "on the ask card",
  board: "on the Board",
  details: "on the issue page",
  document: "in a document",
  global: "on every page",
  inbox: "in the Inbox",
  issue: "on the issue page",
  margin: "on every page with a margin",
  "project-list": "in a project's lists",
  "project-page": "on a project's pages",
  threads: "on the Threads tab",
  tree: "in the Conversation tab's tree",
};

export const LIVE_TOGETHER: readonly (readonly [KeySurface, KeySurface])[] = [
  ["issue", "document"],
  ["issue", "threads"],
  ["issue", "ask"],
  ["issue", "tree"],
  ["threads", "ask"],
  ["inbox", "ask"],
  ["inbox", "document"],
  ["ask", "document"],
  ["project-page", "project-list"],
  ["project-page", "board"],
  ["project-page", "architecture"],
];

const ON_EVERY_PAGE_BUT: Partial<Record<KeySurface, readonly KeySurface[]>> = {
  global: [],
  margin: ["details"],
};

const KEEPS_EVERY_LETTER: readonly KeySurface[] = ["tree"];

export const SHARED_BY_FOCUS: readonly (readonly [string, string])[] = [
  ["inbox.reply", "inbox.change-answer"],
  ["threads.read-pane", "issue.labels"],
  ["inbox.reply", "ask.rewrite"],
  ["inbox.change-answer", "ask.rewrite"],
  ["inbox.agree", "ask.hand-on"],
  ["inbox.compose", "ask.decline"],
  ["threads.reply", "ask.rewrite"],
  ["document.define-selection", "ask.define"],
];

export function sharedByFocus(one: string, two: string): boolean {
  return SHARED_BY_FOCUS.some(
    ([first, second]) => (first === one && second === two) || (first === two && second === one)
  );
}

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

export const BROWSER_KEYS: readonly { readonly does: string; readonly keys: readonly string[] }[] =
  [
    {
      does: "open, close and reopen windows and tabs",
      keys: ["$mod+n", "$mod+Shift+n", "$mod+Shift+p", "$mod+t", "$mod+Shift+t", "$mod+w"],
    },
    { does: "close the window or quit", keys: ["$mod+Shift+w", "$mod+q", "$mod+F4"] },
    {
      does: "go to another tab or window",
      keys: [
        "$mod+Tab",
        "$mod+Shift+Tab",
        "$mod+PageUp",
        "$mod+PageDown",
        "$mod+1",
        "$mod+2",
        "$mod+3",
        "$mod+4",
        "$mod+5",
        "$mod+6",
        "$mod+7",
        "$mod+8",
        "$mod+9",
        "$mod+`",
        "$mod+{",
        "$mod+}",
        "$mod+|",
      ],
    },
    {
      does: "go back, forward or home",
      keys: ["Alt+ArrowLeft", "Alt+ArrowRight", "Alt+Home", "$mod+[", "$mod+]", "$mod+Shift+h"],
    },
    { does: "reload the page", keys: ["F5", "Shift+F5", "$mod+F5", "$mod+r", "$mod+Shift+r"] },
    { does: "find in the page", keys: ["$mod+f", "$mod+g", "$mod+Shift+g", "F3", "Shift+F3"] },
    { does: "print, save or open a file", keys: ["$mod+p", "$mod+s", "$mod+o"] },
    {
      does: "zoom the page",
      keys: ["$mod+=", "$mod+-", "$mod+0"],
    },
    {
      does: "go to the address bar or the search bar",
      keys: ["$mod+l", "$mod+k", "$mod+e", "Alt+d", "F6", "Shift+F6"],
    },
    {
      does: "bookmark the page or show bookmarks",
      keys: ["$mod+d", "$mod+Shift+d", "$mod+b", "$mod+Shift+b", "$mod+Shift+o"],
    },
    {
      does: "show history, downloads, page information or settings",
      keys: ["$mod+h", "$mod+y", "$mod+j", "$mod+Shift+j", "$mod+i", "$mod+,", "$mod+Shift+Delete"],
    },
    {
      does: "show the page's source or the developer tools",
      keys: ["$mod+u", "$mod+Shift+i", "$mod+Shift+c", "$mod+Shift+k", "F12"],
    },
    {
      does: "use the browser's menus, window and caret",
      keys: ["Alt+f", "Alt+e", "$mod+m", "$mod+Shift+m", "F1", "F7", "F10", "F11"],
    },
  ];

const BROWSER_COMBOS: readonly KeyCombo[] = BROWSER_KEYS.flatMap(({ keys }) =>
  keys.map((key) => parseChord(key)[0] as KeyCombo)
);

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

function listed(words: readonly string[], conjunction: "and" | "or"): string {
  if (words.length < 2) return words.join("");
  return `${words.slice(0, -1).join(", ")} ${conjunction} ${words[words.length - 1]}`;
}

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
    .filter((key) => FIELD_COMMAND_KEYS[key] !== true)
    .map((key) => key.toUpperCase()),
  "and"
);

function keyText(keys: string): string {
  return keyTokens(keys).join(" then ");
}

function holdsCommand(combo: KeyCombo): boolean {
  return combo.control || combo.meta || combo.mod;
}

function isReserved(combo: KeyCombo): boolean {
  if (combo.alt || holdsCommand(combo)) return false;
  return /^[0-9]$/.test(combo.key) || RESERVED_KEYS[combo.key] === true;
}

function holdsBrowserCommand(combo: KeyCombo, isMac: boolean): boolean {
  return combo.mod || (isMac ? combo.meta : combo.control);
}

function isBrowsers(combo: KeyCombo, isMac: boolean): boolean {
  return BROWSER_COMBOS.some(
    (listed) =>
      holdsBrowserCommand(combo, isMac) === listed.mod &&
      combo.alt === listed.alt &&
      combo.shift === listed.shift &&
      combo.key.toLowerCase() === listed.key.toLowerCase()
  );
}

function actsInField(combo: KeyCombo, isMac: boolean): boolean {
  if (holdsCommand(combo)) {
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

function startsWithLetter(chord: readonly KeyCombo[]): boolean {
  const first = chord[0];
  return first !== undefined && /^[a-z]$/i.test(first.key) && !first.alt && !holdsCommand(first);
}

function liveTogether(one: KeySurface, two: KeySurface): boolean {
  return (
    one === two ||
    LIVE_TOGETHER.some(
      ([first, second]) => (first === one && second === two) || (first === two && second === one)
    )
  );
}

function drawnOnPageOf(shell: KeySurface, other: KeySurface): boolean {
  const but = ON_EVERY_PAGE_BUT[shell];
  return but !== undefined && !but.includes(other);
}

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

const LINK_COPY_CHORD = parseChord(LINK_COPY_KEY);

function refused(message: string, other?: string): KeyVerdict {
  return { kind: "refused", message, other };
}

function ownKeysRefusal(
  entry: CatalogueEntry,
  keys: readonly string[],
  isMac: boolean
): KeyVerdict | { chord: readonly KeyCombo[]; key: string }[] {
  const taken: { chord: readonly KeyCombo[]; key: string }[] = [];
  for (const key of keys) {
    const chord = chordOf(key);
    if (chord === null) return refused(`${key} is not a key.`);
    if (chord.some((combo) => combo.alt && combo.key === "Enter")) {
      return refused(`${keyText(key)} opens the link at the caret.`);
    }
    if (chord.some(isReserved)) {
      return refused(
        `${keyText(key)} is not free: the digits, the arrows, Enter, Escape, Tab and Space keep their own actions.`
      );
    }
    if (!entry.keys.includes(key) && chord.some((combo) => isBrowsers(combo, isMac))) {
      return refused(`${keyText(key)} is the browser's own key.`);
    }
    if (
      entry.inEditable === true &&
      !entry.keys.includes(key) &&
      chord.some((combo) => actsInField(combo, isMac))
    ) {
      const command = `${keyText("$mod")} or ${keyText(isMac ? "Control" : "Meta")}`;
      const macControl = isMac
        ? ` With ${keyText("Control")}, a Mac text field also uses ${MAC_FIELD_CONTROL_LISTED}.`
        : "";
      return refused(
        `${keyText(key)} would be taken from every text field: ${entry.label} also works while you type, so its key needs ${command} with a key other than ${FIELD_COMMAND_LISTED}, or ${keyText("Alt")} with a key that types nothing, such as ${keyText("Alt+Enter")}.${macControl}`
      );
    }
    if (isStrictPrefix(LINK_COPY_CHORD, chord, isMac)) {
      return refused(
        `${keyText(LINK_COPY_KEY)}, ${LINK_COPY_LABEL}, is the first press of ${keyText(key)}.`
      );
    }
    for (const earlier of taken) {
      if (sameChord(earlier.chord, chord, isMac))
        return refused(`${keyText(key)} is listed twice.`);
      const [shorter, longer] = isStrictPrefix(earlier.chord, chord, isMac)
        ? [earlier.key, key]
        : isStrictPrefix(chord, earlier.chord, isMac)
          ? [key, earlier.key]
          : [undefined, undefined];
      if (shorter !== undefined && longer !== undefined) {
        return refused(
          `${keyText(shorter)} is the first press of ${keyText(longer)}, both keys of ${entry.label}.`
        );
      }
    }
    taken.push({ chord, key });
  }
  return taken;
}

export function refusalOf(
  action: string,
  keys: readonly string[],
  personKeys: HeldKeys,
  catalogue: RefusalCatalogue = KEYMAP_CATALOGUE,
  isMac: boolean = IS_MAC,
  pageKeys: readonly PageKey[] = PAGE_KEYS
): KeyVerdict {
  const entry = catalogue[action];
  if (entry === undefined) return refused(`${action} is not an action.`);
  if (keys.length > 0 && entry.keys.length === 0 && (entry.fixedKeys?.length ?? 0) > 0) {
    return refused(`${entry.label} keeps its own keys.`);
  }
  const taken = ownKeysRefusal(entry, keys, isMac);
  if (!Array.isArray(taken)) return taken;

  const notices = new Map<string, KeyNotice>();
  const notice = (found: KeyNotice) => notices.set(JSON.stringify(found), found);
  const holders: readonly KeyHolder[] = [
    ...Object.entries(catalogue)
      .filter(([other]) => other !== action)
      .map(([other, otherEntry]) => ({
        action: other,
        keys: [...(personKeys[other] ?? otherEntry.keys), ...(otherEntry.fixedKeys ?? [])],
        label: otherEntry.label,
        shell: otherEntry.scope === "global",
        surface: otherEntry.surface,
      })),
    ...pageKeys.map(({ keys: held, label, surface }) => ({
      keys: held,
      label,
      shell: false,
      surface,
    })),
  ];
  for (const holder of holders) {
    for (const otherKey of holder.keys) {
      const otherChord = chordOf(otherKey);
      if (otherChord === null) continue;
      for (const { chord, key } of taken) {
        if (isStrictPrefix(chord, otherChord, isMac)) {
          return refused(
            `${keyText(key)} is the first press of ${keyText(otherKey)}, ${holder.label}.`,
            holder.action
          );
        }
        if (isStrictPrefix(otherChord, chord, isMac)) {
          return refused(
            `${keyText(otherKey)}, ${holder.label}, is the first press of ${keyText(key)}.`,
            holder.action
          );
        }
        if (!sameChord(chord, otherChord, isMac)) continue;
        if (holder.action !== undefined && sharedByFocus(action, holder.action)) continue;
        if (liveTogether(entry.surface, holder.surface)) {
          if (lettersKeptApart(entry.surface, holder.surface, chord)) continue;
          return refused(`${keyText(key)} is already the key of ${holder.label}.`, holder.action);
        }
        if (
          !drawnOnPageOf(entry.surface, holder.surface) &&
          !drawnOnPageOf(holder.surface, entry.surface)
        ) {
          continue;
        }
        const shell = entry.scope === "global";
        if (shell === holder.shell) {
          return refused(`${keyText(key)} is already the key of ${holder.label}.`, holder.action);
        }
        if (shell) notice({ action, place: PAGE_PLACES[holder.surface] });
        else if (holder.action !== undefined) {
          notice({ action: holder.action, place: PAGE_PLACES[entry.surface] });
        }
      }
    }
  }
  return { kind: "accepted", notices: [...notices.values()] };
}

interface KeyHolder {
  readonly action?: string;
  readonly keys: readonly string[];
  readonly label: string;
  readonly shell: boolean;
  readonly surface: KeySurface;
}

function lettersKeptApart(one: KeySurface, two: KeySurface, chord: readonly KeyCombo[]): boolean {
  return (
    one !== two &&
    chord.length === 1 &&
    startsWithLetter(chord) &&
    (KEEPS_EVERY_LETTER.includes(one) || KEEPS_EVERY_LETTER.includes(two))
  );
}

export function noticeLines(
  action: string,
  notices: readonly KeyNotice[],
  catalogue: RefusalCatalogue = KEYMAP_CATALOGUE
): string[] {
  const own = notices.filter((found) => found.action === action);
  const lines =
    own.length === 0
      ? []
      : [
          `Not ${listed(
            own.map(({ place }) => place),
            "or"
          )}.`,
        ];
  for (const found of notices) {
    if (own.includes(found)) continue;
    lines.push(`${catalogue[found.action]?.label ?? found.action} does not work ${found.place}.`);
  }
  return lines;
}
