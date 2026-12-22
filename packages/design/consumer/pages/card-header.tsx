import { CardHeader, CardHeaderIssueName, EmptyState } from "@legion/design/compositions";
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
  const [current, setCurrent] = useState(0);
  const [result, setResult] = useState("No action");
  const [priority, setPriority] = useState<0 | 1 | 2 | 3 | null>(1);
  const [snoozed, setSnoozed] = useState(false);
  const [pinned, setPinned] = useState(false);
  const narrow = useSyncExternalStore(subscribeToPhoneSize, () => matchMedia(phone).matches);
  const surface = new URLSearchParams(location.search).get("card");
  const reading = narrow && surface !== "outside" && surface !== "no-issue";
  const hasIssue = surface !== "no-issue";
  const closed = surface === "closed";
  const word = states[current];
  return (
    <div className="flex flex-col gap-4">
      <article aria-label="Example ask" className={reading ? "max-md:-mx-6" : undefined}>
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
          {...(hasIssue ? { issue } : {})}
          placement={reading ? "phone-strip" : "head"}
          urgency={{
            level: priority,
            ...(!closed ? { urgency: "high" as const } : {}),
            chevron: !closed,
            onPriorityChange: setPriority,
          }}
          kind={{ kind: "question", word: "Question" }}
          who={{ author: { kind: "person", name: "Alice" } }}
          time={{ relative: "2 hours ago", full: "2026-12-18 10:30 UTC" }}
          status={{
            issue: { domain: "issue", state: "todo" },
            ...(!reading || closed ? { record: { word: "Answered" } } : {}),
            ...(word === undefined || word === ""
              ? {}
              : current < 4
                ? { write: { word } }
                : { wording: { word } }),
          }}
          {...(snoozed ? { snooze: { kind: "indefinite" as const } } : {})}
          actions={[
            {
              kind: "button",
              label: "Snooze",
              compactIcon: "snooze",
              onPress: () => {
                setSnoozed((value) => !value);
                setResult("Snoozed");
              },
            },
            ...(reading
              ? [
                  {
                    kind: "button" as const,
                    label: "Dismiss",
                    onPress: () => setResult("Dismissed"),
                  },
                ]
              : []),
            {
              kind: "menu",
              label: "More",
              items: [
                { label: "Open page", onPress: () => setResult("Opened page") },
                { label: "Unavailable", disabled: true, onPress: () => setResult("Invalid press") },
              ],
            },
            ...(reading
              ? [
                  {
                    kind: "button" as const,
                    label: pinned ? "Unpin" : "Pin",
                    compactIcon: "pin" as const,
                    pressed: pinned,
                    onPress: () => setPinned((value) => !value),
                  },
                ]
              : []),
          ]}
        />
        <p data-testid="card-question">Does the plan cover this case?</p>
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
