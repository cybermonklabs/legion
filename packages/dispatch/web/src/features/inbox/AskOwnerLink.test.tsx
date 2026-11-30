import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { plannerAgentRow } from "../threads/replies-fixture";
import { AskOwnerLink, InboxOwnerLink, ThreadOwnerLine } from "./AskOwnerLink";
import { issueAsk } from "./inbox-fixture";

const LONG_TITLE =
  "The sandbox tree checkpoint fences and the node release that follows them on the cluster";

// An owner that opens the owner's hover card carries no native title on the link itself, and the
// words it cuts carry their whole text as their own tooltip (the design's Part 5, 21.2 rule 4). An
// owner that opens no card - an Agent row's session - carries its whole name as its title instead.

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
