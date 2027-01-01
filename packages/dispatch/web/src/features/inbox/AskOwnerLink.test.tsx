import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { plannerAgentRow } from "../threads/replies-fixture";
import { AskOwnerLink, InboxOwnerLink, ThreadOwnerLine } from "./AskOwnerLink";
import { issueAsk } from "./inbox-fixture";

const LONG_TITLE =
  "The sandbox tree checkpoint fences and the node release that follows them on the cluster";

test("an issue owner opens the issue's hover card, carries no title, and cuts only its title; the key stays whole", () => {
  const view = render(
    <MemoryRouter>
      <AskOwnerLink owner={{ issue: { key: "CORE-12", title: LONG_TITLE } }} />
    </MemoryRouter>
  );
  try {
    const link = view.getByRole("link");
    expect(link.getAttribute("data-dispatch-ref")).toContain("CORE-12");
    expect(link.hasAttribute("title")).toBe(false);
    expect(link.querySelector("[title]")).toBeNull();
    expect(link.querySelector<HTMLElement>(".truncate")?.textContent).toBe(LONG_TITLE);
    const key = link.querySelector<HTMLElement>(".shrink-0");
    expect(key?.textContent).toBe("CORE-12");
    expect(key?.classList.contains("truncate")).toBe(false);
  } finally {
    view.unmount();
  }
});

test("a phone strip's issue owner has hidden floor and minimum measures and keeps its whole name and title", () => {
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
    expect(link.parentElement?.querySelector(':scope > [data-strip-size="I…"]')).toHaveAttribute(
      "aria-hidden",
      "true"
    );
    expect(link.querySelector('[data-strip-size="T…"]')).toHaveAttribute("aria-hidden", "true");
  } finally {
    view.unmount();
  }
});

test("a phone strip's card title keeps the strip's reserved room and names the whole issue", () => {
  const key = "HOLD-1";
  const fullName = `${key} ${LONG_TITLE}`;
  const view = render(
    <MemoryRouter>
      <AskOwnerLink cardTitle fitStrip owner={{ issue: { key, title: LONG_TITLE } }} />
    </MemoryRouter>
  );
  try {
    const link = view.getByRole("link", { name: fullName });
    expect(link.getAttribute("title")).toBe(fullName);
    expect(link.querySelector('[data-strip-size="T…"]')).toHaveAttribute("aria-hidden", "true");
  } finally {
    view.unmount();
  }
});

test("a phone strip keeps an opening emoji whole in both owner measures", () => {
  const view = render(
    <MemoryRouter>
      <AskOwnerLink fitStrip owner={{ issue: { key: "🚀 Launch", title: "" } }} />
    </MemoryRouter>
  );
  try {
    const sizes = [...view.container.querySelectorAll("[data-strip-size]")].map((measure) =>
      measure.getAttribute("data-strip-size")
    );
    expect(sizes).toEqual(["🚀…", "🚀 L…"]);
  } finally {
    view.unmount();
  }
});

test("a short phone owner key measures its whole width and one-character minimum without adding text", () => {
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
    expect(link.parentElement?.querySelector(':scope > [data-strip-size="T…"]')).toHaveAttribute(
      "aria-hidden",
      "true"
    );
    expect(view.container.querySelector('[data-strip-size="TSK…"]')).toBeNull();
    expect(view.container.textContent).toBe(`${key}${LONG_TITLE}`);
    expect(link).toHaveAttribute("title", `${key} ${LONG_TITLE}`);
  } finally {
    view.unmount();
  }
});

test("a phone strip's document owner measures its floor and minimum and keeps the whole label", () => {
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
    expect(view.container.querySelector('[data-strip-size="C…"]')).toHaveAttribute(
      "aria-hidden",
      "true"
    );
  } finally {
    view.unmount();
  }
});

test("a phone strip with no owner measures the floor and minimum of Document ask", () => {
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
    expect(view.container.querySelector('[data-strip-size="D…"]')).toHaveAttribute(
      "aria-hidden",
      "true"
    );
    expect(view.queryByRole("link")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a document owner opens the document's hover card and carries no title", () => {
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
    expect(link.querySelector("[title]")).toBeNull();
    expect(link.querySelector<HTMLElement>("span.truncate")?.textContent).toBe(`CORE · ${name}`);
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
