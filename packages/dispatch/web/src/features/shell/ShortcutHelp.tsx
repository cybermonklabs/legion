import { type ReactNode, useRef, useState } from "react";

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
import { type KeyBindingDescription, type KeymapScope, keyTokens } from "./keymap";
import { useCloseOnNavigation, useDialog } from "./useDialog";

/** Every scope's heading in `?`; the compiler checks this record covers `KeymapScope`. */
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

/**
 * Section order in `?`: the ask card's keys first, since a card in hand is what the reader acts
 * on and its scope takes a key before any other; then the shell's own scope, then page scopes
 * outermost first, then dialogs. Registration order would do, except React runs child layout
 * effects first, so a page that mounts straight into its Board would list `board` above
 * `project`.
 *
 * A scope left out here is drawn nowhere, which no type catches: `ShortcutHelp.test.tsx` holds
 * this list to the scopes `SCOPE_LABELS` names.
 */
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

/** What the dialog's list of shortcuts is called while it runs past the dialog and scrolls. */
export const SHORTCUT_LIST = "Shortcut list";

/** A line of `?`: what it does, the keys that do it, and whether they apply right now. */
type ShortcutRow = Pick<KeyBindingDescription, "enabled" | "id" | "keys" | "label">;

/**
 * The keys that writing boxes and editors take for themselves, which `?` lists after the scopes,
 * under "Writing": the keys that send and add a line, the two marks the live view's box reads in
 * what is typed, the three marks that open the reference picker, then the list keys: the newline
 * key's two rows, Tab, Shift+Tab and the exit. Enter sends or saves in two boxes, the live view's
 * and the one at the bottom of the new issue page (`IssueComposer`), whose newline key is
 * Shift+Enter. An ask's option label adds the next option on Enter, Ctrl+Enter included, since a
 * label is one line. Every other box adds a line on Enter, and that includes each box of the
 * default issue page, its Conversation tab's box too. Each row of Enter or Shift+Enter therefore
 * names the boxes it holds for. `/` opens the live view's list
 * where it starts the message or follows a space or a line break (`AgentThread.tsx`'s
 * `slashAtCaret`), and `!` at the start of a Send or Aside is the session's shell input. `@`, `#`
 * and `[[` open the reference picker on the kinds each mark names (`REF_PICKER_TRIGGERS`), and
 * only where a word starts (`readTrigger`). They are no keymap
 * bindings, since a binding would take `Enter`, `Tab` or a typed mark from the box, so the
 * registry never describes them and they always apply. `Control` is written out because the exit
 * is the Control key on a Mac too, where `$mod` shows as Command. Each direction of the exit has a
 * row of its own: both on one row are wider than a phone's screen.
 */
const WRITING_KEYS: readonly ShortcutRow[] = [
  {
    enabled: true,
    id: "send",
    keys: ["$mod+Enter"],
    label: "Send, or add the next option in an ask's option label",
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
      "New line in the live view's box and the new issue page's bottom box. A plain new line in every other box",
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
    keys: ["@"],
    label: "At the start of a word, pick an agent, a role or a person to link to",
  },
  {
    enabled: true,
    id: "pick-issue",
    keys: ["#"],
    label: "At the start of a word, pick an issue to link to",
  },
  {
    enabled: true,
    id: "pick-anything",
    keys: ["[["],
    label:
      "At the start of a word, pick any issue, document, ask, comment, message, component, agent, role or person to link to",
  },
  {
    enabled: true,
    id: "next-item",
    keys: ["Enter", "Shift+Enter"],
    label:
      "After a list item's marker, start the next item with the line's indent, quote marks and last marker: a number counts on, and a task gets an empty box. Shift+Enter in the live view's box and the new issue page's bottom box",
  },
  {
    enabled: true,
    id: "end-list",
    keys: ["Enter", "Shift+Enter"],
    label:
      "On a list item that holds only its marker, end the list: the line is left blank and the cursor goes to a new line below. Shift+Enter in the live view's box and the new issue page's bottom box",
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

/** The heading of `WRITING_KEYS` in `?`, and the scope word the filter matches them by. */
const WRITING_LABEL = "Writing";

/**
 * Every registered shortcut, grouped by scope, then the keys that writing boxes and editors take
 * for themselves (`WRITING_KEYS`): the send and newline keys, the live view's `/` and `!`, the
 * reference picker's `@`, `#` and `[[`, then the list keys. All are live-filtered. `snapshot` is
 * the registry as it stood when `?` was pressed — with focus still on the row the user was on, so
 * per-row bindings report the right availability — and `null` while closed. Inactive rows are
 * greyed. A route change closes it, like the search palette.
 */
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
  // The list of shortcuts holds words and no control, and Firefox makes a box that scrolls a Tab
  // stop of its own, so the list's box is named for what it lists while it runs past the dialog.
  // Watched while the dialog is open: closed, it draws no box.
  useNamedScrollers(list, { enabled: open, name: SHORTCUT_LIST, selfOnly: true });
  useCloseOnNavigation(open, onClose);

  if (snapshot === null) {
    return null;
  }

  const needle = filter.trim().toLowerCase();
  const matches = (entry: ShortcutRow, scope: string) =>
    `${entry.label} ${entry.keys.join(" ")} ${scope}`.toLowerCase().includes(needle);
  // A palette-only action has no keys; `?` is the list of keys, so it has nothing to show here.
  const keyed = snapshot.filter((entry) => entry.keys.length > 0);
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

/** One heading of `?` and its lines. */
function ShortcutSection({
  label,
  rows,
}: {
  label: string;
  rows: readonly ShortcutRow[];
}): ReactNode {
  return (
    <section aria-label={label} className="mb-4 last:mb-0">
      <h3
        className={`mb-1 px-2 text-xs font-semibold tracking-wide uppercase ${textMutedOnSurface}`}
      >
        {label}
      </h3>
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

const kbdClass = `rounded px-1.5 py-0.5 font-mono text-xs font-medium ${kbdHint}`;

/**
 * The keys that run a binding, as `?` and the palette both show them: `["1", …, "9"]` collapses
 * to `1 – 9`, other alternatives are listed with "or", and no keys renders nothing.
 */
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
              // A chord can repeat a key (g g), and its place tells the two apart.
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
