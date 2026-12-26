import { type ReactNode, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { SearchBox } from "../../components/SearchBox";
import { useNamedScrollers } from "../../components/scroll-box-names";
import { textPrimaryOnSurface } from "../../theme/classes";
import {
  backdrop50,
  borderDefault,
  card,
  kbdHint,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { REF_PICKER_TRIGGERS, type RefPickerDoor } from "../refs/ref-picker";
import {
  appKeymap,
  type KeyBindingDescription,
  type KeymapScope,
  keyTokens,
  useKeymapRevision,
} from "./keymap";
import { LINK_COPY_KEY, LINK_COPY_LABEL } from "./link-copy";
import { useCloseOnNavigation, useDialog } from "./useDialog";

export const SCOPE_LABELS: Record<KeymapScope, string> = {
  "agent-live": "Agent workspace",
  agents: "Agents",
  answers: "Answered by you",
  architecture: "Architecture",
  ask: "Ask card",
  board: "Board",
  delivery: "Delivery",
  dialog: "Dialog",
  document: "Document",
  global: "Global",
  inbox: "Inbox",
  issue: "Issue",
  project: "Project",
};

export const SCOPE_ORDER: readonly KeymapScope[] = [
  "ask",
  "global",
  "project",
  "architecture",
  "board",
  "issue",
  "document",
  "inbox",
  "agents",
  "agent-live",
  "answers",
  "delivery",
  "dialog",
];

export const SHORTCUT_LIST = "Shortcut list";
export const SHORTCUTS_SECTION_ID = "keyboard-shortcuts";

type ShortcutRow = Pick<KeyBindingDescription, "enabled" | "id" | "keys" | "label">;

function pickerKeys(door: RefPickerDoor): string[] {
  return REF_PICKER_TRIGGERS.filter((trigger) => trigger.door === door).map(({ chars }) => chars);
}

const WRITING_KEYS: readonly ShortcutRow[] = [
  {
    enabled: true,
    id: "send",
    keys: ["$mod+Enter"],
    label:
      "Send. In an ask's option label, add the next option, and in its option description, nothing",
  },
  {
    enabled: true,
    id: "send-on-enter",
    keys: ["Enter"],
    label: "Send or save in the live view's box and the new issue page's bottom box",
  },
  {
    enabled: true,
    id: "new-line",
    keys: ["Enter"],
    label:
      "New line in every other box, including each box of the default issue page. The next option in an ask's option label",
  },
  {
    enabled: true,
    id: "new-line-where-enter-sends",
    keys: ["Shift+Enter"],
    label:
      "New line in the live view's box and the new issue page's bottom box. A plain new line in every other box, but the next option in an ask's option label",
  },
  {
    enabled: true,
    id: "live-view-list",
    keys: ["/"],
    label:
      "In the live view's box, pick a delivery mode, or in a Send or Aside one of the session's commands or skills",
  },
  {
    enabled: true,
    id: "shell-input",
    keys: ["!"],
    label:
      "At the start of a Send or Aside in the live view's box, run the rest of the line as a shell command, if the session supports shell input",
  },
  {
    enabled: true,
    id: "pick-party",
    keys: pickerKeys("parties"),
    label:
      "At the start of a word, in any box but a Threads message box, pick an agent, a role or a person to link to",
  },
  {
    enabled: true,
    id: "pick-issue",
    keys: pickerKeys("issues"),
    label: "At the start of a word, in any box but a Threads message box, pick an issue to link to",
  },
  {
    enabled: true,
    id: "pick-anything",
    keys: pickerKeys("all"),
    label:
      "At the start of a word, in any box but a Threads message box, pick any issue, document, ask, comment, message, component, agent, role or person to link to",
  },
  {
    enabled: true,
    id: "next-item",
    keys: ["Enter", "Shift+Enter"],
    label:
      "With the cursor in or after a list item's words, end the line there and start the next item with the line's indent and quote marks, its outer markers written as spaces of their width, and its last marker: a number counts on, and a task gets an empty box. Shift+Enter in the live view's box and the new issue page's bottom box",
  },
  {
    enabled: true,
    id: "end-list",
    keys: ["Enter", "Shift+Enter"],
    label:
      "With the cursor at the end of a list item that holds only its marker, end the list: the line keeps only its quote marks, and the cursor goes to a new line below that starts with them. Shift+Enter in the live view's box and the new issue page's bottom box",
  },
  { enabled: true, id: "indent", keys: ["Tab"], label: "Indent a list item" },
  { enabled: true, id: "outdent", keys: ["Shift+Tab"], label: "Outdent a list item" },
  {
    enabled: true,
    id: "leave-forward",
    keys: ["Control+M Tab"],
    label: "Leave a list to the next control",
  },
  {
    enabled: true,
    id: "leave-back",
    keys: ["Control+M Shift+Tab"],
    label: "Leave a list to the previous control",
  },
];

const WRITING_LABEL = "Writing";

export function ShortcutHelp({
  onClose,
  snapshot,
}: {
  onClose: () => void;
  snapshot: readonly KeyBindingDescription[] | null;
}): ReactNode {
  const open = snapshot !== null;
  const [filter, setFilter] = useState("");
  const filterRef = useRef<HTMLInputElement>(null);
  const dialog = useDialog<HTMLDivElement>({ initialFocusRef: filterRef, onClose, open });
  const list = useRef<HTMLDivElement>(null);
  useNamedScrollers(list, { enabled: open, name: SHORTCUT_LIST, selfOnly: true });
  useCloseOnNavigation(open, onClose);
  useKeymapRevision();

  if (snapshot === null) {
    return null;
  }

  const needle = filter.trim().toLowerCase();
  const matches = (entry: ShortcutRow, scope: string) =>
    `${entry.label} ${entry.keys.join(" ")} ${scope}`.toLowerCase().includes(needle);
  const registeredKeys = new Map(
    appKeymap.describe().map(({ scope, id, keys }) => [`${scope}.${id}`, keys])
  );
  const keyed = [
    ...snapshot.map((entry) => ({
      ...entry,
      keys: registeredKeys.get(`${entry.scope}.${entry.id}`) ?? entry.keys,
    })),
    {
      enabled: true,
      id: "copy-link-address",
      keys: [LINK_COPY_KEY],
      label: LINK_COPY_LABEL,
      scope: "global" as const,
    },
  ].filter((entry) => entry.keys.length > 0);
  const shown = needle === "" ? keyed : keyed.filter((entry) => matches(entry, entry.scope));
  const scopes = SCOPE_ORDER.filter((scope) => shown.some((entry) => entry.scope === scope));
  const writing =
    needle === "" ? WRITING_KEYS : WRITING_KEYS.filter((entry) => matches(entry, WRITING_LABEL));

  return (
    <>
      <div aria-hidden="true" className={`fixed inset-0 z-40 ${backdrop50}`} onClick={onClose} />
      <div className="pointer-events-none fixed inset-0 z-50 flex items-start justify-center xl:p-4 xl:pt-20">
        <div
          aria-label="Keyboard shortcuts"
          aria-modal="true"
          className={`pointer-events-auto flex max-h-full w-full flex-col overflow-hidden border shadow-2xl xl:max-w-2xl xl:rounded-lg ${card} ${borderDefault}`}
          ref={dialog.containerRef}
          role="dialog"
        >
          <div className={`flex items-center gap-3 border-b p-3 ${borderDefault}`}>
            <h2 className={`text-base font-semibold ${textPrimaryOnSurface}`}>
              Keyboard shortcuts
            </h2>
            <SearchBox
              className="min-w-0 flex-1"
              label="Filter shortcuts"
              onChange={setFilter}
              placeholder="Filter"
              ref={filterRef}
              value={filter}
            />
            <button
              className={`min-h-11 rounded-lg px-3 text-sm font-medium ${textMutedOnSurface}`}
              onClick={onClose}
              type="button"
            >
              Close
            </button>
          </div>
          <Link
            className={`block px-3 py-2 text-sm ${textMutedOnSurface}`}
            onClick={onClose}
            to={`/settings#${SHORTCUTS_SECTION_ID}`}
          >
            Change shortcuts in Settings
          </Link>
          <div className="overflow-y-auto p-3" ref={list}>
            {shown.length === 0 && writing.length === 0 ? (
              <p className={`px-2 py-3 text-sm ${textMutedOnSurface}`}>No shortcuts match</p>
            ) : (
              <>
                {scopes.map((scope) => (
                  <ShortcutSection
                    key={scope}
                    label={SCOPE_LABELS[scope]}
                    rows={shown.filter((entry) => entry.scope === scope)}
                  />
                ))}
                {writing.length === 0 ? null : (
                  <ShortcutSection label={WRITING_LABEL} rows={writing} />
                )}
              </>
            )}
          </div>
        </div>
      </div>
    </>
  );
}

function ShortcutSection({
  label,
  rows,
}: {
  label: string;
  rows: readonly ShortcutRow[];
}): ReactNode {
  return (
    <section aria-label={label} className="mb-4 last:mb-0">
      <h3 className={`mb-1 px-2 text-xs font-semibold ${textMutedOnSurface}`}>{label}</h3>
      <ul>
        {rows.map((entry) => (
          <li
            className={`flex min-h-11 items-center justify-between gap-4 rounded-lg px-2 py-1.5 text-sm ${
              entry.enabled ? textPrimaryOnSurface : `opacity-50 ${textMutedOnSurface}`
            }`}
            data-enabled={entry.enabled}
            key={entry.id}
          >
            <span>{entry.label}</span>
            <KeyHints keys={entry.keys} />
          </li>
        ))}
      </ul>
    </section>
  );
}

export const kbdClass = `rounded-md px-1 font-mono text-xs font-medium ${kbdHint}`;

export function KeyHints({ keys }: { keys: readonly string[] }): ReactNode {
  const first = keys[0];
  const last = keys[keys.length - 1];
  const consecutive =
    keys.length > 2 &&
    first !== undefined &&
    last !== undefined &&
    keys.every(
      (key, index) => key.length === 1 && key.charCodeAt(0) === first.charCodeAt(0) + index
    );
  if (consecutive) {
    return (
      <span className="flex shrink-0 items-center gap-1">
        <kbd className={kbdClass}>{first}</kbd>
        <span className={`text-xs ${textMutedOnSurface}`}>–</span>
        <kbd className={kbdClass}>{last}</kbd>
      </span>
    );
  }
  return (
    <span className="flex shrink-0 items-center gap-2">
      {keys.map((chord, alternative) => (
        <span className="flex items-center gap-1" key={chord}>
          {alternative === 0 ? null : <span className={`text-xs ${textMutedOnSurface}`}>or</span>}
          {keyTokens(chord).map((token, position) => (
            <kbd
              className={kbdClass}
              // biome-ignore lint/suspicious/noArrayIndexKey: a chord can repeat a key (g g), and its place tells the two apart.
              key={`${position}:${token}`}
            >
              {token}
            </kbd>
          ))}
        </span>
      ))}
    </span>
  );
}
