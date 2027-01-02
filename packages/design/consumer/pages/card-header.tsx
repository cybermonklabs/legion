import {
  CardHeader,
  CardHeaderIssueName,
  type CardHeaderStatus,
  type CardHeaderUrgency,
  type CardHeaderWording,
  EmptyState,
} from "@legion/design/compositions";
import { Button } from "@legion/design/ui";
import { useState, useSyncExternalStore } from "react";

export const title = "Card header";

const states = ["", "Saving…", "Saved", "Could not save", "Rewriting…", "Rewritten"];
const issue = {
  kind: "issue",
  issueKey: "CORE-1",
  title: "Review the plan and validate its evidence before opening the pull request",
  href: "#core",
} as const;
const phone = "(width < 1024px)";

function subscribeToPhoneSize(changed: () => void) {
  const media = matchMedia(phone);
  media.addEventListener("change", changed);
  return () => media.removeEventListener("change", changed);
}

export function Page() {
  const params = new URLSearchParams(location.search);
  const priorityCase = params.get("priority");
  const inherited = priorityCase === "inherited" || priorityCase === "inherited-unlinked";
  const [current, setCurrent] = useState(0);
  const [result, setResult] = useState("No action");
  const [priority, setPriority] = useState<0 | 1 | 2 | 3 | null>(inherited ? null : 1);
  const [priorityWrite, setPriorityWrite] = useState<"pending" | "failed">();
  const [showingOriginal, setShowingOriginal] = useState(false);
  const [snoozed, setSnoozed] = useState<"indefinite" | "until" | null>(
    params.get("snooze") === "indefinite" || params.get("snooze") === "until"
      ? (params.get("snooze") as "indefinite" | "until")
      : null
  );
  const [pinned, setPinned] = useState(false);
  const [marked, setMarked] = useState(false);
  const narrow = useSyncExternalStore(subscribeToPhoneSize, () => matchMedia(phone).matches);
  const surface = params.get("card");
  const width = params.get("cardWidth");
  const reading = narrow && surface !== "outside" && surface !== "no-issue" && surface !== "item";
  const headerIssue =
    surface === "no-issue"
      ? undefined
      : surface === "item"
        ? { kind: "item" as const, title: issue.title }
        : issue;
  const closed = surface === "closed";
  const head = params.get("head");
  const settled = head === "settled" || head === "restore";
  const pane = params.get("host") === "pane" || head === "restore";
  const conversation = params.get("host") === "conversation";
  const word = states[current];
  const urgency = {
    level: inherited && priority === null ? (0 as const) : priority,
    ...(!closed && !settled
      ? {
          urgency: params.get("urgency") === "blocking" ? ("blocking" as const) : ("high" as const),
        }
      : {}),
    ...(inherited && priority === null
      ? {
          source: {
            issueKey: "CORE-2",
            ...(priorityCase === "inherited" ? { href: "#core-parent" } : {}),
          },
        }
      : {}),
    chevron: !closed,
    onPriorityChange: (level: typeof priority) => {
      setResult("Priority picked");
      if (level === null && priorityCase === "pending") setPriorityWrite("pending");
      else if (level === null && priorityCase === "retry") setPriorityWrite("failed");
      else setPriority(level);
    },
    ...(priorityWrite === "pending" ? { write: { kind: "pending" as const } } : {}),
    ...(priorityWrite === "failed"
      ? {
          write: {
            kind: "failed" as const,
            detail: "Could not update the priority level of CORE-1.",
            retry: {
              kind: "button" as const,
              label: "Retry",
              onPress: () => {
                setPriorityWrite(undefined);
                setPriority(null);
              },
            },
          },
        }
      : {}),
  } satisfies CardHeaderUrgency;
  const wording = {
    kind: "rewritten" as const,
    showingOriginal,
    onToggle: () => setShowingOriginal((value) => !value),
  } satisfies CardHeaderWording;
  const badge = params.get("badge");
  let byline: Pick<CardHeaderStatus, "wording" | "write"> = {};
  if (badge === "write-failed") {
    byline = {
      write: {
        kind: "failed",
        detail: "The answer was not recorded.",
        action: { kind: "button", label: "Retry", onPress: () => setResult("Retried") },
      },
      wording,
    };
  } else if (badge === "rewrite-failed") {
    byline = {
      wording: {
        kind: "failed",
        detail: "The rewrite did not finish.",
        onRetry: () => setResult("Retried"),
      },
    };
  } else if (badge === "rewriting" || word === "Rewriting…") {
    byline = { wording: { kind: "rewriting" } };
  } else if (badge === "toggle" || word === "Rewritten") {
    byline = { wording };
  } else if (word) {
    byline = { write: { word } };
  }
  return (
    <div className="flex flex-col gap-4">
      <article
        aria-label="Example ask"
        className={reading ? "max-md:-mx-6" : undefined}
        style={{ width: width === null ? undefined : `${width}px` }}
      >
        {reading ? (
          <nav
            aria-label="Inbox reading navigation"
            className="mb-px flex h-11 items-center gap-2"
            data-inbox-reading-bar=""
          >
            <Button onClick={() => setResult("Back")}>Back</Button>
            <div className="min-w-0 flex-1">
              <CardHeaderIssueName issue={issue} onStrip />
            </div>
            <Button onClick={() => setResult("Previous")}>Previous</Button>
            <Button onClick={() => setResult("Next")}>Next</Button>
          </nav>
        ) : null}
        <CardHeader
          {...(headerIssue === undefined ? {} : { issue: headerIssue })}
          placement={reading ? "phone-strip" : "head"}
          {...(reading || pane
            ? {}
            : { mark: { label: "Mark CORE-1", checked: marked, onCheckedChange: setMarked } })}
          urgency={urgency}
          status={{
            issue: { domain: "issue", state: "todo" },
            ...(settled || closed ? { record: { word: params.get("record") ?? "Answered" } } : {}),
            ...byline,
          }}
          {...(reading || pane ? {} : { replied: "Rae" })}
          actions={{
            ...(reading
              ? {}
              : {
                  assign: {
                    kind: "button" as const,
                    label: "Assign to me",
                    onPress: () => setResult("Assigned"),
                  },
                }),
            ...(settled
              ? {}
              : {
                  snooze: {
                    kind: "button" as const,
                    label: "Snooze",
                    onPress: () => {
                      setSnoozed((value) => (value === null ? "indefinite" : null));
                      setResult("Snoozed");
                    },
                  },
                }),
            dismiss: {
              kind: "button",
              label: head === "restore" ? "Move to Inbox" : "Dismiss",
              onPress: () => setResult(head === "restore" ? "Moved to Inbox" : "Dismissed"),
            },
            ...(conversation
              ? {
                  pin: {
                    kind: "button" as const,
                    label: pinned ? "Unpin" : "Pin",
                    pressed: pinned,
                    onPress: () => {
                      setPinned((value) => !value);
                      setResult(pinned ? "Unpinned" : "Pinned");
                    },
                  },
                }
              : {}),
            more: {
              kind: "menu",
              label: "More",
              items: [
                { label: "Open page", onPress: () => setResult("Opened page") },
                { label: "Unavailable", disabled: true, onPress: () => setResult("Invalid press") },
              ],
            },
          }}
          {...(reading
            ? {}
            : {
                steps: {
                  previous: () => setResult("Previous"),
                  next: () => setResult("Next"),
                  list: { hidden: false, onToggle: () => setResult("List") },
                },
              })}
          {...(params.get("kind") === "none"
            ? {}
            : params.get("kind") === "approval"
              ? { kind: { kind: "approval" as const, word: "Approval request" } }
              : { kind: { kind: "question" as const, word: "Question" } })}
          who={{ author: { kind: "person", name: "Alice" } }}
          time={{ relative: "2 hours ago", full: "2026-12-18 10:30 UTC" }}
          {...(snoozed === "indefinite"
            ? { snooze: { kind: "indefinite" as const } }
            : snoozed === "until"
              ? {
                  snooze: {
                    kind: "until" as const,
                    at: { relative: "Jan 4", full: "2027-01-04 09:00 UTC" },
                  },
                }
              : {})}
        />
        <p data-testid="card-question">
          {badge !== "toggle"
            ? "Does the plan cover this case?"
            : showingOriginal
              ? "Was this case covered in the plan?"
              : "Does the plan cover this case?"}
        </p>
      </article>
      <Button onClick={() => setCurrent((value) => (value + 1) % states.length)}>Next state</Button>
      <p data-testid="card-action-result" role="status">
        {result}
      </p>
      <EmptyState
        label="Results"
        message="No requests yet."
        marks={{ "data-testid": "empty-results" }}
        tabIndex={-1}
        elementTiming="empty-results"
        action={{
          kind: "button",
          label: "Create request",
          onPress: () => setResult("Created request"),
        }}
      />
    </div>
  );
}
