import type { AskUrgency } from "@legion/contracts";
import {
  type ComponentProps,
  createContext,
  type FocusEvent,
  type ReactNode,
  useContext,
} from "react";
import type { PriorityView } from "../../features/issue/issue-priority";
import { closestMatching } from "../../features/shell/roving";
import { listFocusRing, textMutedOnSurface } from "../../theme/shell-classes";
import { CompactAge, Timestamp } from "./age";
import { WindowSlotContext } from "./ListFrame";
import { listRow } from "./list-row";
import { usePaintMark } from "./paint-mark";
import { PriorityTag } from "./priority";
import { compactAgeWords } from "./relative-time";
import { StatusMark } from "./status";
import { UrgencyBadge } from "./urgency";

const ROW_CONTROL_SELECTOR = "a, button, input, label, select, textarea";

const AGE_CLASS = `ml-auto shrink-0 text-xs ${textMutedOnSurface}`;

export function compactInboxRowAge(at: string | undefined, clock: number): string | undefined {
  return at === undefined ? undefined : compactAgeWords(at, clock);
}

export const HostedRowContext = createContext(false);

export function InboxRowShell({
  children,
  group: groupKey,
  hold,
  id,
  onRelease,
  onSelect,
  section,
  selected,
}: {
  children: ReactNode;
  group: string;
  hold?: number | undefined;
  id: string;
  onRelease: (() => void) | undefined;
  onSelect: ((id: string, event?: Event) => void) | undefined;
  section: string;
  selected: boolean;
}): ReactNode {
  const slot = useContext(WindowSlotContext);
  const releaseOnFocusOut =
    onRelease === undefined
      ? undefined
      : (event: FocusEvent<HTMLLIElement>) => {
          if (!event.currentTarget.contains(event.relatedTarget)) onRelease();
        };
  const look = onSelect === undefined ? { className: `group ${listFocusRing}` } : listRow(selected);
  return (
    // biome-ignore lint/a11y/useKeyWithClickEvents: the keyboard selects a row through the Inbox's own registry (`j`, `k` and the arrows); the click is the pointer's way to that same selection.
    <li
      {...look}
      aria-current={selected ? "true" : undefined}
      aria-posinset={slot === undefined ? undefined : slot.index + 1}
      aria-setsize={slot?.count}
      className={`rounded-lg ${look.className}${hold === undefined ? "" : " overflow-hidden [overflow-anchor:none]"}`}
      data-dd-action-name={onSelect === undefined ? undefined : "Inbox open"}
      data-inbox-group={groupKey}
      data-inbox-row={id}
      data-inbox-row-held={hold === undefined ? undefined : ""}
      data-inbox-section={section}
      data-inbox-selected={selected ? "true" : undefined}
      data-index={slot?.index}
      data-list-part="inbox-row-frame"
      onBlur={releaseOnFocusOut}
      onClick={
        onSelect === undefined
          ? undefined
          : (event) => {
              if (
                event.target instanceof Element &&
                closestMatching(event.target, ROW_CONTROL_SELECTOR) !== null
              ) {
                return;
              }
              onSelect(id, event.nativeEvent);
            }
      }
      onPointerLeave={onRelease}
      ref={slot?.measure}
      style={hold === undefined ? undefined : { height: `${hold}px` }}
      tabIndex={-1}
    >
      {children}
    </li>
  );
}

function HostedShell({ children }: ComponentProps<typeof InboxRowShell>): ReactNode {
  return children;
}

export type ShortRowPart =
  | "approval"
  | "check"
  | "kind"
  | "title"
  | "end"
  | "handled"
  | "owner"
  | "actions"
  | "text"
  | "after";

export function ShortRowFrame({
  age,
  ageWords,
  at,
  children,
  context = true,
  group: groupKey,
  id,
  onRelease,
  onSelect,
  priority,
  section,
  selected,
  status,
  urgency,
}: {
  age: "compact" | "relative";
  ageWords?: string;
  at: string;
  children: (part: ShortRowPart) => ReactNode;
  context?: boolean;
  group: string;
  id: string;
  onRelease: (() => void) | undefined;
  onSelect: (id: string, event?: Event) => void;
  priority: PriorityView;
  section: string;
  selected: boolean;
  status?: string | undefined;
  urgency: AskUrgency | null;
}): ReactNode {
  const text = children("text");
  const actions = children("actions");
  const Shell = useContext(HostedRowContext) ? HostedShell : InboxRowShell;
  const mark = usePaintMark("inbox-content");
  return (
    <Shell
      group={groupKey}
      id={id}
      onRelease={onRelease}
      onSelect={onSelect}
      section={section}
      selected={selected}
    >
      <div
        className={`@container/inbox-row flex flex-col gap-1 py-1 xl:any-pointer-coarse:gap-2 ${context ? "" : "xl:any-pointer-coarse:py-2 xl:any-pointer-coarse:pr-2"}`}
      >
        <div
          className="flex items-center gap-2 row-tight:flex-wrap row-tight:gap-y-1"
          data-inbox-row-head=""
        >
          {children("check")}
          {children("kind")}
          <div className="contents row-tight:order-last row-tight:flex row-tight:min-w-0 row-tight:basis-full row-tight:items-center row-tight:gap-2 row-tight:pl-6">
            {children("title")}
          </div>
          {age === "compact" ? (
            <CompactAge at={at} className={AGE_CLASS} elementTiming={mark} words={ageWords} />
          ) : (
            <Timestamp at={at} className={AGE_CLASS} elementTiming={mark} />
          )}
          {children("end")}
        </div>
        {context ? (
          <div
            className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1 pl-6"
            data-inbox-row-context=""
          >
            {children("approval")}
            <PriorityTag priority={priority} tooltip />
            <UrgencyBadge urgency={urgency} />
            <div className="flex min-w-0 grow items-baseline gap-2 row-tight:basis-40 row-tight:flex-wrap row-tight:gap-y-1">
              {children("handled")}
              {status === undefined ? null : (
                <span
                  className="relative -mr-1 inline-flex h-5 shrink-0 items-center text-sm before:content-['\200b']"
                  data-inbox-row-status=""
                >
                  <StatusMark labelled status={status} />
                </span>
              )}
              {children("owner")}
              {actions == null ? null : (
                <div
                  className="ml-auto flex shrink-0 items-center gap-2 xl:any-pointer-coarse:gap-4 row-tight:basis-full row-tight:flex-wrap row-tight:justify-end row-tight:empty:hidden"
                  data-inbox-row-actions=""
                >
                  {actions}
                </div>
              )}
            </div>
          </div>
        ) : null}
        {text == null ? null : (
          <div className="min-w-0 pl-6 text-sm" data-inbox-row-text="">
            {text}
          </div>
        )}
        {children("after")}
      </div>
    </Shell>
  );
}
