import {
  type CardBadgeValue,
  CardByline,
  CardHeader,
  type CardHeaderIssue,
  type CardHeaderList,
  type CardHeaderProps,
  type CardHeaderSnooze,
  EmptyState,
} from "@legion/design/compositions";
import { Button } from "@legion/design/ui";
import { useId, useState } from "react";

export const title = "Card header";

const ISSUES: Readonly<Record<string, CardHeaderIssue>> = {
  document: {
    href: "#document",
    kind: "document",
    name: "Runbook",
    note: "Project document",
    project: "CORE",
    tall: true,
  },
  issue: {
    href: "#core",
    issueKey: "CORE-1",
    kind: "issue",
    title: "Review the plan and validate its evidence before opening the pull request",
  },
  session: { href: "#session", kind: "session", name: "Release bot" },
};

const KINDS: Readonly<Record<string, CardHeaderProps["kind"]>> = {
  approval: { sign: "approval", word: "Approval request" },
  question: { sign: "question", word: "Question" },
};

const ASKED_AT = {
  dateTime: "2027-01-02T07:00:00Z",
  title: "2 January 2027, 07:00",
  words: "2 hours ago",
};

const BACK_AT = {
  dateTime: "2027-01-04T09:00:00Z",
  title: "4 January 2027, 09:00",
  words: "in 2 days",
};

const CHANGES = [
  "Saved",
  "Rewriting",
  "Rewritten",
  "Original",
  "Rewrite failed",
  "Snoozing",
  "Snoozed",
  "Un-snoozing",
  "Not snoozed",
] as const;
type Change = (typeof CHANGES)[number];

const BADGE_WORDS = ["Rewriting…", "Rewrite failed", "Rewritten", "Original"];

function badgeOf(change: Change, onPress: () => void): CardBadgeValue | undefined {
  if (change === "Rewriting") return { label: "Rewriting…", tone: "muted" };
  if (change === "Rewritten") {
    const press = { hint: "Show the original wording", onClick: onPress };
    return { label: "Rewritten", press, tone: "neutral" };
  }
  if (change === "Original") {
    return {
      label: "Original",
      press: { hint: "Show the rewrite", onClick: onPress },
      tone: "muted",
    };
  }
  if (change === "Rewrite failed") {
    const press = { hint: "The server did not answer. Try again", onClick: onPress };
    return { label: "Rewrite failed", press, tone: "danger" };
  }
  return undefined;
}

function useList(name: string, onPress: () => void): CardHeaderList {
  const id = useId();
  const shownId = `${id}-shown`;
  const nameId = `${id}-name`;
  return {
    button: {
      "aria-expanded": false,
      "aria-haspopup": "listbox",
      "aria-labelledby": `${nameId} ${shownId}`,
      onClick: onPress,
    },
    name,
    nameId,
    shownId,
  };
}

export function Page() {
  const params = new URLSearchParams(location.search);
  const [result, setResult] = useState("No action");
  const [pinned, setPinned] = useState(false);
  const [marked, setMarked] = useState(false);
  const [failed, setFailed] = useState(params.has("refused"));
  const [until, setUntil] = useState(params.get("snooze"));
  const says = (words: string) => () => setResult(words);
  const settled = params.get("head") === "settled";
  const place = (params.get("place") ?? "card") as NonNullable<CardHeaderProps["place"]>;
  const level = params.get("level");
  const width = params.get("cardWidth");
  const priority = useList("Priority of CORE-1", says("Priority list"));
  const snooze = useList("Snooze Ship it?", () => setUntil("cleared"));
  const [step, setStep] = useState(0);
  const change = CHANGES[step] ?? "Saved";
  const snoozing = change === "Snoozing";
  const unsnoozing = change === "Un-snoozing";
  const back = change === "Snoozed" || unsnoozing ? "cleared" : until;
  const snoozes: CardHeaderSnooze =
    back === null
      ? {
          hint: "Snooze Ship it?",
          list: snoozing
            ? { ...snooze, button: { ...snooze.button, "aria-disabled": true } }
            : snooze,
          says: snoozing ? "Snoozing Ship it?…" : undefined,
          until: null,
          word: snoozing ? "Snoozing…" : "Snooze",
        }
      : {
          hint: "Un-snooze Ship it?",
          press: {
            held: unsnoozing,
            name: "Un-snooze Ship it?",
            onPress: () => setUntil(null),
          },
          says: unsnoozing ? "Un-snoozing Ship it?…" : undefined,
          until: back === "cleared" ? "cleared" : BACK_AT,
          word: unsnoozing ? "Un-snoozing…" : "Un-snooze",
        };
  return (
    <div className="flex flex-col gap-4">
      <article
        aria-label="Example ask"
        className="relative"
        style={{ width: width === null ? undefined : `${width}px` }}
      >
        <CardHeader
          actions={{
            assign: {
              label: "Assign to me",
              name: "Assign CORE-1 to me",
              onPress: says("Assigned"),
            },
            dismiss: params.has("dismiss")
              ? { label: "Dismiss", name: "Dismiss: Ship it?", onPress: says("Dismissed") }
              : undefined,
            more: {
              button: { "aria-haspopup": "menu", onClick: says("More") },
              copied: params.has("copied"),
              name: "More",
            },
            pin: {
              label: pinned ? "Unpin" : "Pin",
              onPress: () => setPinned(!pinned),
              pressed: pinned,
            },
            snooze: settled ? undefined : snoozes,
          }}
          flow={params.get("flow") === "line" ? "line" : "wrap"}
          issue={ISSUES[params.get("issue") ?? "issue"]}
          kind={KINDS[params.get("kind") ?? "question"]}
          mark={
            params.has("unmarked")
              ? undefined
              : { checked: marked, label: "Select Ship it?", onCheckedChange: setMarked }
          }
          noteOver="article"
          notes={
            failed || change === "Not snoozed"
              ? [
                  {
                    alert: true,
                    discard: { label: "Discard", onPress: () => setFailed(false) },
                    id: "snooze",
                    kind: "refused",
                    retry: { label: "Retry", onPress: says("Retried") },
                    words: "Could not snooze Ship it?: the server refused the time.",
                  },
                ]
              : []
          }
          place={place}
          priority={{
            chevron: !settled,
            level: level === "none" ? null : level === "0" ? 0 : 1,
            list: priority,
            source: params.has("inherited")
              ? { href: "#core-parent", issueKey: "CORE-2", word: "from" }
              : undefined,
            waits: false,
          }}
          replied={params.get("replied") ?? (params.has("unmarked") ? undefined : "Rae")}
          status={{
            issue: { state: "todo", word: "Todo" },
            record: settled ? (params.get("record") ?? "Answered") : undefined,
          }}
          urgency={settled ? undefined : params.get("urgency") === "blocking" ? "blocking" : "high"}
        />
        <div className="px-4 pt-3">
          <CardByline
            asked="asked"
            badge={badgeOf(change, says("Pressed the badge"))}
            badgeWords={BADGE_WORDS}
            place={place === "reading" ? "reading" : "card"}
            time={{ ...ASKED_AT, short: "2h ago" }}
            who={{ avatar: { kind: "person", name: "Rae" }, title: "Rae" }}
          >
            Rae
          </CardByline>
        </div>
        <p className="p-4" data-testid="card-question">
          Does the plan cover this case? <a href="#plan">Plan</a>
        </p>
      </article>
      <p data-testid="card-action-result" role="status">
        {result}
      </p>
      <Button onClick={() => setStep((step + 1) % CHANGES.length)}>Next change</Button>
      <output aria-label="Change">{change}</output>
      <EmptyState
        label="Results"
        message="No requests yet."
        marks={{ "data-testid": "empty-results" }}
        tabIndex={-1}
        elementTiming="empty-results"
        action={{
          kind: "button",
          label: "Create request",
          onPress: says("Created request"),
        }}
      />
      <Button onClick={says("No action")}>Clear the result</Button>
    </div>
  );
}
