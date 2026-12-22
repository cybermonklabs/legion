import * as compositions from "@legion/design/compositions";
import { Button } from "@legion/design/ui";
import { useState } from "react";

export const title = "Card header";

// Read the real package exports so the same scene runs on the pre-feature checkpoint.
const CardHeader = Reflect.get(compositions, "CardHeader");
const EmptyState = Reflect.get(compositions, "EmptyState");
const states = ["Open", "Saving…", "Saved", "Could not save", "Rewriting…", "Rewritten"];

export function Page() {
  const [current, setCurrent] = useState(0);
  const [result, setResult] = useState("No action");
  return (
    <div className="flex flex-col gap-4">
      <article aria-label="Example ask">
        {CardHeader && (
          <CardHeader
            issue={{ kind: "issue", issueKey: "CORE-1", title: "Review the plan", href: "#core" }}
            urgency={{ level: 1, urgency: "high" }}
            kind={{ kind: "question", word: "Question" }}
            who={{ author: { kind: "person", name: "Alice" }, beforeAuthor: "Asked by " }}
            time={{ relative: "2 hours ago", full: "2026-12-18 10:30 UTC" }}
            status={{ record: { domain: "issue", state: "todo" }, write: { word: states[current] } }}
            actions={[
              { kind: "button", label: "Snooze", onPress: () => setResult("Snoozed") },
              {
                kind: "menu",
                label: "More",
                items: [
                  { label: "Open page", onPress: () => setResult("Opened page") },
                  { label: "Unavailable", disabled: true, onPress: () => setResult("Invalid press") },
                ],
              },
            ]}
          />
        )}
        <p data-testid="card-body" className="mt-3">Does the plan cover this case?</p>
      </article>
      <Button onClick={() => setCurrent((value) => (value + 1) % states.length)}>Next state</Button>
      <p role="status">{result}</p>
      {EmptyState && (
        <EmptyState
          label="Results"
          message="No requests yet."
          marks={{ "data-testid": "empty-results" }}
          tabIndex={-1}
          elementTiming="empty-results"
          action={{ kind: "button", label: "Create request", onPress: () => setResult("Created request") }}
        />
      )}
    </div>
  );
}
