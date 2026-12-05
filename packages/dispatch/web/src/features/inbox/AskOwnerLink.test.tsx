import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { plannerAgentRow, replyRow } from "../threads/replies-fixture";
import { AskOwnerLink, InboxOwnerLink, ThreadOwnerLine } from "./AskOwnerLink";
import { issueAsk } from "./inbox-fixture";

const LONG_TITLE =
  "The sandbox tree checkpoint fences and the node release that follows them on the cluster";

// An owner that opens the owner's hover card carries no native title on the link itself, and the
// words it cuts carry their whole text as their own tooltip (the design's Part 5, 21.2 rule 4). An
// owner that opens no card - an Agent row's session - carries its whole name as its title instead.
// The phone strip's owner (`fitStrip`) is the one exception: it opens the card and also carries
// its whole key and title as its title.

test("an issue owner opens the issue's hover card, cuts only its title with its whole text as its tooltip; the key stays whole", () => {
  const view = render(
    <MemoryRouter>
      <AskOwnerLink owner={{ issue: { key: "CORE-12", title: LONG_TITLE } }} />
    </MemoryRouter>
  );
  try {
    const link = view.getByRole("link");
    expect(link.getAttribute("data-dispatch-ref")).toContain("CORE-12");
    expect(link.hasAttribute("title")).toBe(false);
    const cut = link.querySelector<HTMLElement>(".truncate");
    expect(cut?.textContent).toBe(LONG_TITLE);
    expect(cut?.getAttribute("title")).toBe(`CORE-12 ${LONG_TITLE}`);
    // The key is its own element, never the one that shortens.
    const key = link.querySelector<HTMLElement>(".shrink-0");
    expect(key?.textContent).toBe("CORE-12");
    expect(key?.classList.contains("truncate")).toBe(false);
  } finally {
    view.unmount();
  }
});

test("a phone strip's issue owner has one hidden floor measure and keeps its whole name and title", () => {
  const key = "INFRAXYZ-1";
  const fullName = `${key} ${LONG_TITLE}`;
  const view = render(
    <MemoryRouter>
      <AskOwnerLink fitStrip owner={{ issue: { key, title: LONG_TITLE } }} />
    </MemoryRouter>
  );
  try {
    const link = view.getByRole("link", { name: fullName });
    expect(link.textContent).toBe(`${key}${LONG_TITLE}`);
    expect(link.getAttribute("title")).toBe(fullName);
    expect(link.parentElement?.querySelector(':scope > [data-strip-size="INF…"]')).toHaveAttribute(
      "aria-hidden",
      "true"
    );
    // The cell is sized by its floor alone, which is both its min-content and its max-content
    // width, so the strip can never squeeze the key below it (`StripTitle`): no measure of one
    // character and an ellipsis stands beside it.
    expect(link.parentElement?.querySelector(':scope > [data-strip-size="I…"]')).toBeNull();
    // The title inside the link keeps its own minimum, the first character and an ellipsis.
    expect(link.querySelector('[data-strip-size="T…"]')).toHaveAttribute("aria-hidden", "true");
  } finally {
    view.unmount();
  }
});

test("a phone strip keeps an opening emoji whole in the owner's floor and in the title's one-character minimum", () => {
  const view = render(
    <MemoryRouter>
      <AskOwnerLink fitStrip owner={{ issue: { key: "🚀 Launch", title: "🚀 Lift-off" } }} />
    </MemoryRouter>
  );
  try {
    const sizes = [...view.container.querySelectorAll("[data-strip-size]")].map((measure) =>
      measure.getAttribute("data-strip-size")
    );
    // The title's own measures (`StripText`) stand inside the link, before the owner's floor
    // (`StripTitle`), which is the cell's one measure.
    expect(sizes).toEqual(["🚀…", "🚀 Lift-off", "🚀 L…"]);
  } finally {
    view.unmount();
  }
});

test("a short phone owner key measures its whole width without adding text", () => {
  const key = "TSK-4";
  const view = render(
    <MemoryRouter>
      <AskOwnerLink fitStrip owner={{ issue: { key, title: LONG_TITLE } }} />
    </MemoryRouter>
  );
  try {
    const link = view.getByRole("link", { name: `${key} ${LONG_TITLE}` });
    expect(view.container.querySelector('[data-strip-size="TSK-4"]')).toHaveAttribute(
      "aria-hidden",
      "true"
    );
    // A key of five characters or fewer is its own floor, and the floor is the cell's only
    // measure (`StripTitle`).
    expect(link.parentElement?.querySelector(':scope > [data-strip-size="T…"]')).toBeNull();
    expect(view.container.querySelector('[data-strip-size="TSK…"]')).toBeNull();
    expect(view.container.textContent).toBe(`${key}${LONG_TITLE}`);
    expect(link).toHaveAttribute("title", `${key} ${LONG_TITLE}`);
  } finally {
    view.unmount();
  }
});

test("a phone strip's document owner measures its floor and keeps the whole label", () => {
  const fullName = "CORE · Nightly ledger replay";
  const view = render(
    <MemoryRouter>
      <AskOwnerLink
        fitStrip
        owner={{ document: { name: "Nightly ledger replay", project: "CORE", slug: "runbook" } }}
      />
    </MemoryRouter>
  );
  try {
    const link = view.getByRole("link", { name: fullName });
    expect(link.getAttribute("title")).toBe(fullName);
    expect(view.container.querySelector('[data-strip-size="COR…"]')).toHaveAttribute(
      "aria-hidden",
      "true"
    );
    expect(view.container.querySelector('[data-strip-size="C…"]')).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a phone strip with no owner measures the floor of Document ask", () => {
  const view = render(
    <InboxOwnerLink
      ask={issueAsk({ issue: undefined, issue_key: null })}
      fitStrip
      rowOwner={false}
    />
  );
  try {
    expect(view.getByText("Document ask").getAttribute("title")).toBe("Document ask");
    expect(view.container.querySelector('[data-strip-size="Doc…"]')).toHaveAttribute(
      "aria-hidden",
      "true"
    );
    expect(view.container.querySelector('[data-strip-size="D…"]')).toBeNull();
    expect(view.queryByRole("link")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a document owner opens the document's hover card, its cut name's whole text its tooltip", () => {
  const name = "Runbook for the nightly ledger replay and the audit export that follows it";
  const view = render(
    <MemoryRouter>
      <AskOwnerLink owner={{ document: { name, project: "CORE", slug: "runbook" } }} />
    </MemoryRouter>
  );
  try {
    const link = view.getByRole("link");
    expect(link.getAttribute("data-dispatch-ref")).toContain("runbook");
    expect(link.hasAttribute("title")).toBe(false);
    const cut = link.querySelector<HTMLElement>("span.truncate");
    expect(cut?.textContent).toBe(`CORE · ${name}`);
    expect(cut?.getAttribute("title")).toBe(`CORE · ${name}`);
  } finally {
    view.unmount();
  }
});

test("an Agent row's owner opens no hover card and carries its whole session name as a title", () => {
  const sessionName = "Reviewing PR #1489 production-check screen fixes at 390px";
  const view = render(
    <MemoryRouter>
      <ThreadOwnerLine
        className="truncate text-sm"
        thread={plannerAgentRow({ session: { id: "planner", name: sessionName } })}
      />
    </MemoryRouter>
  );
  try {
    const owner = view.getByText(sessionName);
    expect(owner.getAttribute("title")).toBe(sessionName);
    expect(owner.closest("[data-dispatch-ref]")).toBeNull();
  } finally {
    view.unmount();
  }
});

// The Inbox row's issue is one unit: its status as one compact icon before the key, no word
// beside it (dispatch://INFRA-6758 R2). The status is optional on the row, so a row from a server
// that does not write the field draws the key and the title alone rather than an empty box.

test("an Inbox row whose issue carries a status draws that status's icon before the key", () => {
  const view = render(
    <MemoryRouter>
      <InboxOwnerLink
        ask={issueAsk({
          issue: {
            assignee: "alice",
            key: "CORE-12",
            status: "in_progress",
            title: "Fix the thing",
          },
        })}
        rowOwner
      />
    </MemoryRouter>
  );
  try {
    const icon = view.container.querySelector("[data-status-icon]");
    expect(icon?.getAttribute("data-status-icon")).toBe("in_progress");
    expect(view.getByRole("link").textContent).toContain("CORE-12");
  } finally {
    view.unmount();
  }
});

test("an Inbox row read from a server that writes no status draws no status icon", () => {
  const view = render(
    <MemoryRouter>
      <InboxOwnerLink
        ask={issueAsk({ issue: { assignee: "alice", key: "CORE-12", title: "Fix the thing" } })}
        rowOwner
      />
    </MemoryRouter>
  );
  try {
    expect(view.container.querySelector("[data-status-icon]")).toBeNull();
    expect(view.getByRole("link").textContent).toContain("CORE-12");
  } finally {
    view.unmount();
  }
});

// A Reply row's issue draws its status the same way, where the replies read carries it, so the
// reply row's key stands on the column of the ask rows' keys (the Inbox list's item 2). The
// status is optional on the row too: a row from a server that writes no status draws the key
// and the title alone.

test("a Reply row whose issue carries a status draws that status's icon before the key", () => {
  const view = render(
    <MemoryRouter>
      <ThreadOwnerLine
        className=""
        thread={replyRow("t1", {
          issue: { key: "CORE-12", status: "in_progress", title: "Fix the thing" },
        })}
      />
    </MemoryRouter>
  );
  try {
    const icon = view.container.querySelector("[data-status-icon]");
    expect(icon?.getAttribute("data-status-icon")).toBe("in_progress");
    expect(view.getByRole("link").textContent).toContain("CORE-12");
  } finally {
    view.unmount();
  }
});

test("a Reply row read from a server that writes no status draws no status icon", () => {
  const view = render(
    <MemoryRouter>
      <ThreadOwnerLine
        className=""
        thread={replyRow("t1", { issue: { key: "CORE-12", title: "Fix the thing" } })}
      />
    </MemoryRouter>
  );
  try {
    expect(view.container.querySelector("[data-status-icon]")).toBeNull();
    expect(view.getByRole("link").textContent).toContain("CORE-12");
  } finally {
    view.unmount();
  }
});
