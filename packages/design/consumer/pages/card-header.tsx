import {
  CardHeader,
  type CardHeaderIssue,
  type CardHeaderList,
  type CardHeaderProps,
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

const BACK_AT = {
  dateTime: "2027-01-04T09:00:00Z",
  title: "4 January 2027, 09:00",
  words: "in 2 days",
};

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
            snooze: settled
              ? undefined
              : until === null
                ? { hint: "Snooze Ship it?", list: snooze, until: null, word: "Snooze" }
                : {
                    hint: "Un-snooze Ship it?",
                    press: { name: "Un-snooze Ship it?", onPress: () => setUntil(null) },
                    until: until === "cleared" ? "cleared" : BACK_AT,
                    word: "Un-snooze",
                  },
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
            failed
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
        <p className="p-4" data-testid="card-question">
          Does the plan cover this case? <a href="#plan">Plan</a>
        </p>
      </article>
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
          onPress: says("Created request"),
        }}
      />
      <Button onClick={says("No action")}>Clear the result</Button>
    </div>
  );
}
