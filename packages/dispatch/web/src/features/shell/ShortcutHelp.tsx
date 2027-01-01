import { Button } from "@legion/design/ui";
import { type ReactNode, useRef, useState } from "react";

import { SearchBox } from "../../components/SearchBox";
import { useNamedScrollers } from "../../components/scroll-box-names";
import { textPrimaryOnSurface } from "../../theme/classes";
import { backdrop50, borderDefault, card, textMutedOnSurface } from "../../theme/shell-classes";
import { REF_PICKER_TRIGGERS, type RefPickerDoor } from "../refs/ref-picker";
import { type EarlyWords, useTakeCaret } from "./early-words";
import { KeyHints } from "./KeyHints";
import type { KeyBindingDescription, KeymapScope } from "./keymap";
import { useCloseOnNavigation, useDialog } from "./useDialog";

const SCOPE_LABELS: Record<KeymapScope, string> = {
  "agent-live": "Agent workspace",
  agents: "Agents",
  answers: "Answered by you",
  architecture: "Architecture",
  ask: "Ask card",
  board: "Board",
  dialog: "Dialog",
  document: "Document",
  global: "Global",
  inbox: "Inbox",
  issue: "Issue",
  project: "Project",
  threads: "Threads",
  tree: "Tree",
};

const SCOPE_ORDER: readonly KeymapScope[] = [
  "ask",
  "global",
  "project",
  "architecture",
  "board",
  "issue",
  "threads",
  "document",
  "inbox",
  "agents",
  "agent-live",
  "answers",
  "tree",
  "dialog",
];

export const SHORTCUT_LIST = "Shortcut list";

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
      "Send. In an ask's answer box, post the words as a reply with no answer; in the Change answer form, save the answer; in the Inbox's Request changes form, send the request for changes. In an ask's option label, add the next option, and in its option description, nothing",
  },
  {
    enabled: true,
    id: "send-answer-from-box",
    keys: ["$mod+Shift+Enter"],
    label: "In an ask's answer box, send the answer: your pick and the words",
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
      "At the start of a word, in any box but a Threads message box, pick an agent, a role, a person or a date",
  },
  {
    enabled: true,
    id: "edit-date",
    keys: ["Alt+ArrowDown"],
    label: "With the cursor inside a saved date in an editable document, reopen the date picker",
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
    label: "Leave the text to the next control",
  },
  {
    enabled: true,
    id: "leave-back",
    keys: ["Control+M Shift+Tab"],
    label: "Leave the text to the previous control",
  },
];

const WRITING_LABEL = "Writing";

export function ShortcutHelp({
  early,
  onClose,
  snapshot,
}: {
  early?: EarlyWords;
  onClose: () => void;
  snapshot: readonly KeyBindingDescription[] | null;
}): ReactNode {
  const open = snapshot !== null;
  const [filter, setFilter] = useState(early?.text ?? "");
  const filterRef = useRef<HTMLInputElement>(null);
  const dialog = useDialog<HTMLDivElement>({ initialFocusRef: filterRef, onClose, open });
  useTakeCaret(early, filterRef);
  const list = useRef<HTMLDivElement>(null);
  useNamedScrollers(list, { enabled: open, name: SHORTCUT_LIST, selfOnly: true });
  useCloseOnNavigation(open, onClose);

  if (snapshot === null) {
    return null;
  }

  const needle = filter.trim().toLowerCase();
  const matches = (entry: ShortcutRow, scope: string) =>
    `${entry.label} ${entry.keys.join(" ")} ${scope}`.toLowerCase().includes(needle);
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
              beside
              label="Filter shortcuts"
              onChange={setFilter}
              placeholder="Filter"
              ref={filterRef}
              value={filter}
            />
            <Button onClick={onClose} variant="ghost">
              Close
            </Button>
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
            className={`flex min-h-11 items-center justify-between gap-4 rounded-lg px-2 py-1 text-sm ${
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
