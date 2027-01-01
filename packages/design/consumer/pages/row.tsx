import {
  type CompactRowProps,
  Row,
  type RowMark,
  type RowStatusState,
} from "@legion/design/compositions";
import {
  Kind,
  type KindValue,
  Link,
  Person,
  PersonAvatar,
  Priority,
  Status,
  shortDay,
  Time,
} from "@legion/design/forms";
import { Button, TooltipsOff } from "@legion/design/ui";
import { type MouseEvent, type ReactNode, useId, useRef, useState } from "react";

export const title = "Rows and forms";

const STATUSES = [
  "triage",
  "icebox",
  "backlog",
  "todo",
  "in_progress",
  "testing",
  "needs_review",
  "retro",
  "done",
] as const;
const KINDS: readonly KindValue[] = [
  { kind: "question", word: "question" },
  { kind: "decision", word: "decision" },
  { kind: "requirement", word: "statement" },
  { kind: "check", word: "check" },
  { kind: "result", word: "result" },
  { kind: "plan-task", word: "plan task" },
  { kind: "plan-role", word: "plan role" },
  { kind: "child-issue", word: "child issue" },
  { kind: "comment", word: "comment" },
  { kind: "message", word: "message" },
  { kind: "reading", word: "reading" },
  { kind: "callout", word: "note" },
  { kind: "component", word: "component" },
  { kind: "conclusion", word: "conclusion" },
  { kind: "document", word: "document" },
  { kind: "handoff", word: "handoff" },
  { kind: "image", word: "image" },
  { kind: "issue", word: "issue" },
  { kind: "approval", word: "approval" },
  { kind: "thread", word: "thread" },
  { kind: "file", word: "file" },
  { kind: "agent", word: "agent" },
];
const BADGE_NAMES = [
  "🚦 Blue",
  "e\u0301 Kim",
  "Ada Kim",
  "Mirror Watcher",
  "Window Warden",
  "Lease index",
  "Mona Reyes",
  "W\u030Aide W\u030Aater",
] as const;
const STATES = [
  ["Idle", "idle"],
  ["Pending", "pending"],
  ["Saving", "saving"],
  ["Saved", "saved"],
  ["Failed", "failed"],
  ["Conflict", "conflict"],
  ["Proposed", "proposed"],
  ["Settled", "settled"],
  ["Overtaken", "overtaken"],
] as const satisfies readonly (readonly [string, RowStatusState])[];

const AGE = {
  relative: "8 minutes ago",
  compact: "8m",
  full: "21 December 2026, 10:00 UTC",
  dateTime: "2026-12-21T10:00:00Z",
};

function Section({
  heading,
  children,
}: {
  readonly heading: string;
  readonly children: ReactNode;
}) {
  const id = useId();
  return (
    <section aria-labelledby={id} className="flex flex-col gap-4">
      <h2 className="font-semibold" id={id}>
        {heading}
      </h2>
      {children}
    </section>
  );
}

function GeneralExample() {
  const [state, setState] = useState<RowStatusState>("idle");
  const [edits, setEdits] = useState(0);
  const [expanded, setExpanded] = useState(false);
  return (
    <Section heading="General row">
      <div className="flex flex-wrap gap-2">
        {STATES.map(([label, value]) => (
          <Button key={value} onClick={() => setState(value)}>
            {`Show ${label}`}
          </Button>
        ))}
      </div>
      <Row
        actions={[
          {
            kind: "button",
            label: "Edit requirement",
            onPress: () => setEdits((count) => count + 1),
          },
          { kind: "copy", label: "Copy reference", text: "dispatch://CORE-72" },
        ]}
        author={{ kind: "person", name: "Robin Diaz", href: "#row" }}
        contextLines={[{ id: "scope", label: "Shaped by:", text: "Keep the same places" }]}
        data-testid="general-row"
        fold={{
          expanded,
          label: expanded ? "Fold requirement" : "Unfold requirement",
          onToggle: () => setExpanded((value) => !value),
        }}
        href="#row"
        kind={{ kind: "decision", word: "Decision" }}
        mark={{ bullet: true }}
        selected
        status={state}
        time={{
          relative: "19 Dec",
          full: "19 December 2026, 10:00 UTC",
          dateTime: "2026-12-19T10:00:00Z",
        }}
        title="Retain the review layout"
      >
        {expanded && <p>The host keeps the row open until it receives a fold press.</p>}
      </Row>
      <p data-testid="general-action-result">Edits: {edits}</p>
    </Section>
  );
}

function MarkedExample({ id, mark }: { readonly id: string; readonly mark: RowMark }) {
  const [presses, setPresses] = useState(0);
  const expanded = presses % 2 === 1;
  return (
    <div data-testid={`fold-${id}`}>
      <Button>{`Before ${id}`}</Button>
      <Row
        fold={{
          expanded,
          label: expanded ? `Fold ${id}` : `Unfold ${id}`,
          onToggle: () => setPresses((count) => count + 1),
        }}
        href="#row"
        mark={mark}
        title={`Read ${id}`}
      >
        {expanded && <p className="pt-2">{`Open ${id}`}</p>}
      </Row>
      <p data-testid="fold-presses">Fold presses: {presses}</p>
    </div>
  );
}

const COMPACT_ROWS = [
  {
    id: "issue",
    label: "Mark INFRA-123456",
    writer: { kind: "agent", name: "Legion architect with a long display name" },
    kind: { kind: "thread", word: "Thread" },
    unread: true,
    reference: {
      key: "INFRA-123456",
      href: "#issue-link",
      status: { domain: "issue", state: "testing" },
    },
    title: "Keep the full title beside the issue key even when the list shortens it",
    previewText: "Read the original note before closing the review and publishing the changes.",
    priority: { level: 1, urgency: "blocking" },
    approval: { tone: "attention", words: "Verification · Awaiting approval" },
  },
  {
    id: "standalone",
    label: "Mark standalone message",
    writer: { kind: "agent", name: "Build watcher" },
    kind: { kind: "message", word: "Message" },
    unread: true,
    prefixWriter: true,
    title: "A message with no issue",
    previewText: "The nightly build has a separate report.",
  },
  {
    id: "document",
    label: "Mark Runbook question",
    writer: { kind: "person", name: "Emma Smith" },
    kind: { kind: "question", word: "Question" },
    reference: {
      kind: "document",
      name: "Runbook",
      label: "CORE · Runbook",
      href: "#document-link",
    },
    previewText: "Does the runbook keep the restart order?",
    priority: { level: null, urgency: "low" },
  },
  {
    id: "approved",
    label: "Mark approved requirement",
    writer: { kind: "person", name: "Robin Diaz" },
    kind: { kind: "approval", word: "Approval" },
    reference: { key: "CORE-72" },
    title: "Keep approval on the same line",
    previewText: "Verification approved the changes.",
    approval: { tone: "success", words: "Approved v3" },
  },
  {
    id: "changed",
    label: "Mark changed approval",
    writer: { kind: "person", name: "Robin Diaz" },
    kind: { kind: "approval", word: "Approval" },
    reference: { key: "CORE-73" },
    title: "The record changed after approval",
    previewText: "Read the change before approving again.",
    approval: { tone: "success", words: "Approved v2", qualification: "changed since" },
  },
  {
    id: "refused",
    label: "Mark changes requested",
    writer: { kind: "person", name: "Robin Diaz" },
    kind: { kind: "approval", word: "Approval" },
    reference: { key: "CORE-74" },
    title: "Make the evidence easier to find",
    previewText: "Verification requests one change.",
    approval: { tone: "attention", words: "Changes requested" },
  },
  {
    id: "not-requested",
    label: "Mark unrequested approval",
    writer: { kind: "person", name: "Robin Diaz" },
    kind: { kind: "approval", word: "Approval" },
    reference: { key: "CORE-75" },
    title: "Approval has not been requested",
    previewText: "The description is ready for a first read.",
    approval: { tone: "muted", words: "Not requested" },
  },
] as const satisfies readonly CompactSample[];

type CompactSample = Omit<CompactRowProps, "layout" | "selection" | "time"> & {
  readonly id: string;
  readonly label: string;
};

type SampleId = (typeof COMPACT_ROWS)[number]["id"];

function CompactHost() {
  const [marked, setMarked] = useState<ReadonlySet<SampleId>>(() => new Set());
  const [focused, setFocused] = useState<SampleId | null>(null);
  const [opened, setOpened] = useState<SampleId | null>(null);
  const [linked, setLinked] = useState<string | null>(null);
  const pointer = useRef("");
  const open = (id: SampleId, event: MouseEvent<HTMLLIElement>) => {
    const pointerType = pointer.current;
    pointer.current = "";
    if (!(event.target instanceof Element) || event.defaultPrevented) return;
    const link = event.target.closest<HTMLAnchorElement>("a[href]");
    if (link !== null) {
      event.preventDefault();
      const keyLink = link.closest('[data-row-part="key"]') !== null;
      const phone = matchMedia("(width < 1024px)").matches;
      if (pointerType === "touch" && event.detail !== 0 && (!phone || keyLink)) {
        setOpened(id);
      } else {
        setLinked(link.getAttribute("href"));
      }
      return;
    }
    if (event.target.closest("button, input, label") === null) setOpened(id);
  };
  return (
    <Section heading="Compact rows">
      <div className="max-w-md max-md:-mx-1 md:pe-2">
        <ul aria-label="Compact example rows" className="w-full" data-testid="compact-list">
          {COMPACT_ROWS.map(({ id, label, ...facts }) => (
            <li
              aria-current={opened === id ? "true" : undefined}
              className="rounded-md aria-[current=true]:bg-surface-hover"
              data-design-focus=""
              data-testid={`compact-${id === "standalone" ? "no-issue" : id}`}
              key={id}
              onBlur={(event) => {
                if (!event.currentTarget.contains(event.relatedTarget)) setFocused(null);
              }}
              onClick={(event) => open(id, event)}
              onFocus={() => setFocused(id)}
              onKeyDown={(event) => {
                if (event.target !== event.currentTarget) return;
                if (event.key === "Enter") setOpened(id);
                if (event.key === "j" || event.key === "k") {
                  const row =
                    event.key === "j"
                      ? event.currentTarget.nextElementSibling
                      : event.currentTarget.previousElementSibling;
                  if (row instanceof HTMLElement) row.focus();
                }
              }}
              onPointerDownCapture={(event) => {
                pointer.current = event.pointerType;
              }}
              tabIndex={-1}
            >
              <Row
                {...facts}
                layout="compact"
                selection={{
                  label,
                  checked: marked.has(id),
                  reveal: focused === id || marked.size > 0,
                  onCheckedChange: (checked) => {
                    setMarked((previous) => {
                      const next = new Set(previous);
                      if (checked) next.add(id);
                      else next.delete(id);
                      return next;
                    });
                  },
                }}
                time={AGE}
              >
                {id === "issue" ? (
                  <>
                    Read the <Link href="#note-link">original note</Link> before closing the review
                    and publishing the changes.
                  </>
                ) : undefined}
              </Row>
            </li>
          ))}
        </ul>
      </div>
      <p data-testid="compact-host-result">
        Opened: {opened ?? "none"}. Linked: {linked ?? "none"}. Marked: {marked.size}.
      </p>
    </Section>
  );
}

export function Page() {
  return (
    <div className="flex min-w-0 flex-col gap-8">
      <h1 className="text-xl font-semibold">{title}</h1>
      <GeneralExample />
      <CompactHost />
      <Section heading="Forms">
        <div className="flex flex-wrap gap-2" data-testid="status-forms">
          {STATUSES.map((state) => (
            <Status key={state} value={{ domain: "issue", state }} />
          ))}
        </div>
        <div className="flex flex-wrap gap-4">
          <Priority value={{ level: 0, urgency: "blocking" }} />
          <Priority value={{ level: 1, urgency: "high" }} />
          <Priority value={{ level: 2, urgency: "medium" }} />
          <Priority value={{ level: 3, urgency: "low", inheritedFrom: "CORE-1" }} />
          <Priority value={{ level: null }} />
        </div>
        <div className="flex flex-wrap gap-4">
          {KINDS.map((kind) => (
            <Kind key={kind.kind} value={kind} />
          ))}
        </div>
        {/* design-allow handHeader: a gallery of the forms side by side, not a card's byline */}
        <div
          className="flex flex-wrap items-baseline gap-4 text-xs text-page-quiet"
          data-testid="signed-forms"
        >
          <Kind quiet value={{ kind: "question", word: "quiet question" }} />
          <TooltipsOff>
            <Person mark="sign" value={{ kind: "person", name: "Ada Kim" }} />
            <Person mark="sign" value={{ kind: "person", name: "Robin Diaz", reader: true }} />
            <Person mark="sign" value={{ kind: "agent", name: "Planner" }} />
            <Person mark="sign" value={{ kind: "unknown" }} />
          </TooltipsOff>
          <Time value={{ relative: shortDay(AGE.dateTime), dateTime: AGE.dateTime }} />
        </div>
        <div className="flex flex-wrap items-center gap-4">
          <PersonAvatar value={{ kind: "person", name: "Ada Kim-Williams" }} />
          <PersonAvatar solid value={{ kind: "person", name: "Ada" }} />
          <PersonAvatar value={{ kind: "agent" }} />
          <PersonAvatar size="medium" value={{ kind: "agent", name: "Planner" }} />
          <PersonAvatar size="large" value={{ kind: "person", name: "Ada Kim-Williams" }} />
        </div>
        <div className="flex flex-wrap items-center gap-4" data-testid="badge-letters">
          {BADGE_NAMES.flatMap((name) =>
            (["agent", "person"] as const).flatMap((kind) =>
              (["small", "medium"] as const).map((size) => (
                <PersonAvatar key={`${name}-${kind}-${size}`} size={size} value={{ kind, name }} />
              ))
            )
          )}
        </div>
        {/* design-allow handHeader: a gallery of the forms side by side, not a card's byline */}
        <div
          className="flex flex-wrap items-center gap-4 text-xs text-text-muted"
          data-testid="badged-authors"
        >
          <Person value={{ kind: "person", name: "Ada Kim-Williams", href: "#row" }} />
          <Person
            value={{
              kind: "agent",
              name: "Planner",
              status: { domain: "agent", state: "running" },
            }}
          />
          <Link href="#row">Read the design</Link>
          <Time value={AGE} />
          <TooltipsOff>
            <Time compact value={AGE} />
          </TooltipsOff>
        </div>
      </Section>
      <Section heading="Outline mark examples">
        <MarkedExample id="status" mark={{ domain: "issue", state: "done" }} />
        <MarkedExample id="kind" mark={{ kind: "decision", word: "Decision" }} />
        <MarkedExample id="bullet" mark={{ bullet: true }} />
        <Row
          data-testid="leaf-status"
          mark={{ domain: "issue", state: "done" }}
          title="Done leaf"
        />
        <Row
          data-testid="leaf-kind"
          mark={{ kind: "decision", word: "Decision" }}
          title="Decision leaf"
        />
        <Row data-testid="leaf-bullet" mark={{ bullet: true }} title="Bullet leaf" />
      </Section>
    </div>
  );
}
