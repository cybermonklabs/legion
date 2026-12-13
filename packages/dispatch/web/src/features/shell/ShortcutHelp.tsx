import { Dialog, DialogClose, DialogPopup, DialogTitle } from "@legion/design/components/Dialog";
import { SearchBox } from "@legion/design/components/SearchBox";
import { useCloseOnNavigation } from "@legion/design/hooks/useCloseOnNavigation";
import {
  type KeyBindingDescription,
  type KeymapScope,
  keyTokens,
} from "@legion/design/shell/keymap";
import { textPrimaryOnSurface } from "@legion/design/theme/classes";
import { kbdHint, textMutedOnSurface } from "@legion/design/theme/shell-classes";
import { type ReactNode, useMemo, useRef, useState } from "react";
import { useNamedScrollers } from "../../components/scroll-box-names";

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
 * The list keys that writing boxes and editors take for themselves, which `?` lists after the
 * scopes, under "Writing". They are no keymap bindings, since a binding would take `Tab` from the
 * box, so the registry never describes them and they always apply. `Control` is written out
 * because the exit is the Control key on a Mac too, where `$mod` shows as Command. Each direction
 * of the exit has a row of its own: both on one row are wider than a phone's screen.
 */
const WRITING_KEYS: readonly ShortcutRow[] = [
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
 * Every registered shortcut, grouped by scope, then the list keys of writing boxes and editors
 * (`WRITING_KEYS`), all live-filtered, in the foundation's Dialog, which owns its Escape, focus
 * trap and focus return. `snapshot` is the registry as it stood when `?` was pressed — with
 * focus still on the row the user was on, so per-row bindings report the right availability —
 * and `null` while closed. Inactive rows are greyed. A route change closes it, like the search
 * palette.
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
  // The list's box mounts inside the dialog's portal after this component's commit, so it is held
  // as state, and the watcher below starts once the box exists.
  const [listBox, setListBox] = useState<HTMLDivElement | null>(null);
  const list = useMemo(() => ({ current: listBox }), [listBox]);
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
    <Dialog
      onOpenChange={(next) => {
        if (!next) onClose();
      }}
      open
    >
      <DialogPopup
        aria-label="Keyboard shortcuts"
        className="max-h-dvh w-full overflow-hidden xl:max-h-[calc(100dvh-var(--space-8))] xl:max-w-2xl"
        initialFocus={() => {
          filterRef.current?.focus({ preventScroll: true });
          return false;
        }}
      >
        <div className="flex items-center gap-3">
          <DialogTitle>Keyboard shortcuts</DialogTitle>
          <SearchBox
            className="min-w-0 flex-1"
            label="Filter shortcuts"
            onChange={setFilter}
            placeholder="Filter"
            ref={filterRef}
            value={filter}
          />
          <DialogClose>Close</DialogClose>
        </div>
        <div className="min-h-0 overflow-y-auto" ref={setListBox}>
          {shown.length === 0 && writing.length === 0 ? (
            <p className={`px-2 py-3 type-body ${textMutedOnSurface}`}>No shortcuts match</p>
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
      </DialogPopup>
    </Dialog>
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
        className={`mb-1 px-2 type-meta font-semibold tracking-wide uppercase ${textMutedOnSurface}`}
      >
        {label}
      </h3>
      <ul>
        {rows.map((entry) => (
          <li
            className={`flex min-h-11 items-center justify-between gap-4 rounded-control px-2 py-1 type-body ${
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

const kbdClass = `rounded-control px-1 py-0 font-mono type-meta font-medium ${kbdHint}`;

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
        <span className={`type-meta ${textMutedOnSurface}`}>–</span>
        <kbd className={kbdClass}>{last}</kbd>
      </span>
    );
  }
  return (
    <span className="flex shrink-0 items-center gap-2">
      {keys.map((chord, alternative) => (
        <span className="flex items-center gap-1" key={chord}>
          {alternative === 0 ? null : <span className={`type-meta ${textMutedOnSurface}`}>or</span>}
          {keyTokens(chord).map((token, position) => (
            <kbd className={kbdClass} key={`${position}:${token}`}>
              {token}
            </kbd>
          ))}
        </span>
      ))}
    </span>
  );
}
