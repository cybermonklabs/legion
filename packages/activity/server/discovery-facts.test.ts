import { expect, test } from "bun:test";
import { discoveryFact } from "./discovery-facts";
import { openDiscovery } from "./discovery-store";

test("existing Discovery candidates keep their evidence and review while showing one fact", () => {
  const db = openDiscovery(":memory:");
  try {
    const evidence = [{ label: "Open issue", url: "https://dispatch.example/issues/VLX-5016" }];
    db.record([
      {
        key: "tree:no-pr:VLX-5016:VLX-5016",
        issueKey: "VLX-5016",
        title: "Many recorded sessions; no pull request link found",
        reason:
          "Timeline shows 114 distinct host/session pairs in the window. The shared pull request view returned no link for this issue. That does not prove no pull request exists.",
        occurredAt: "2026-01-01T00:00:00Z",
        evidence: [...evidence, ...evidence],
      },
    ]);
    const [candidate] = db.list(["VLX-5016"]);
    expect(candidate?.reason).toBe("114 sessions in 24 h, no linked pull request.");
    expect(candidate?.evidence).toEqual(evidence);
    expect(db.resolve(candidate?.id ?? 0, "confirmed")).toBe(true);
    expect(db.list(["VLX-5016"])[0]?.status).toBe("confirmed");
  } finally {
    db.close();
  }
});

test("a reported runner wait remains attributed to its source", () => {
  const db = openDiscovery(":memory:");
  try {
    db.record([
      {
        key: "tree:queue-report:VLX-5003:comment",
        issueKey: "VLX-5003",
        title: "Reported runner queue wait",
        reason:
          "A Dispatch comment reports 34 minutes in the runner queue. This is a status report, not a measurement from provider job timestamps.",
        occurredAt: "2026-01-01T00:00:00Z",
        evidence: [
          {
            label: "Open status report",
            url: "https://dispatch.example/issues/VLX-5003/comments/comment",
          },
        ],
      },
    ]);
    expect(db.list()[0]?.reason).toBe("34 min in the runner queue, per Dispatch comment.");
  } finally {
    db.close();
  }
});

test("older fleet facts retain their durations and estimated amounts without repeated caveats", () => {
  expect(
    discoveryFact(
      "Long session with no matching issue record",
      "The transcript spans 1367 minutes. No matching recent stage or claim record, or issue key in the title, was found. This does not prove that the session had no issue.",
      []
    )
  ).toBe("1367 min of transcript; no matching issue record found.");
  expect(
    discoveryFact(
      "Hourly transcript cost estimate increased",
      "Estimated $49.43 in one UTC hour versus $2.77 in the preceding hour. This is a transcript estimate, not a bill.",
      []
    )
  ).toBe("Estimated transcript cost: $49.43 in one UTC hour, up from $2.77.");
});
