import { beforeAll, expect, spyOn, test } from "bun:test";
import { KeymapProvider } from "@legion/design/shell/KeymapProvider";
import { afterFrameAndTasks } from "@legion/design/testing/frames";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useLayoutEffect, useRef } from "react";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";
import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { Comment, Definition } from "../../api/types";
import { heldSends } from "../conversation/held-sends";
import { useDocumentDefine } from "../doc/document-define";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { MarginSheet } from "./MarginSheet";
import { MarginProvider, marginReplySendKey, useMargin } from "./margin-context";
import { comment, issue, PHONE_WIDTH, resizableViewport } from "./margin-fixture";
import { useMarginSheet } from "./useMarginSheet";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

interface HostDriver {
  margin?: {
    attachActionBarHost(host: HTMLElement): () => void;
    registerActionBar(editor: { setActionBarHost(host: HTMLElement | null): void }): () => void;
  };
  navigate?: NavigateFunction;
  define?: (selection?: Range) => void;
}

/** The public editor-host boundary, not a second editor: the real bar's view, selection and
 *  actions are tested in proof-editor/tests/action-bar-host.test.ts. Here one native bar stands
 *  for that boundary so Base UI's real modal DOM, Tab cycle and nested dialogs can be read. */
function HostPage({
  driver,
  editor,
  root,
}: {
  driver: HostDriver;
  editor: { setActionBarHost(host: HTMLElement | null): void };
  root: { current: HTMLElement };
}) {
  const margin = useMargin();
  driver.margin = margin;
  driver.navigate = useNavigate();
  const addressActs = useRef<AbortController | undefined>(undefined);
  const model = useMarginSheet(addressActs);
  const { registerActionBar } = margin;
  useLayoutEffect(() => registerActionBar(editor), [editor, registerActionBar]);
  const { define, popover } = useDocumentDefine(
    root,
    { document: "spec-artifact" },
    [],
    "d",
    margin.actionBarHost ?? undefined
  );
  driver.define = define;
  return (
    <>
      {popover}
      <MarginSheet model={model} />
    </>
  );
}

function hostFixture({ preselected = true } = {}) {
  const viewport = resizableViewport(PHONE_WIDTH);
  const client = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  client.setQueryData(["issue", issue.key], issue);
  client.setQueryData(["issue", "CORE-2"], { ...issue, key: "CORE-2" });
  client.setQueryData(["inbox"], []);
  client.setQueryData(["asks", issue.key], []);
  client.setQueryData(["asks", "CORE-2"], []);
  client.setQueryData(["user-state"], {});
  client.setQueryData(["comments", issue.key], [comment]);
  client.setQueryData(["comments", "CORE-2"], []);
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const home = document.body.appendChild(document.createElement("div"));
  const text = home.appendChild(document.createElement("p"));
  text.textContent = "A retained selection";
  const bar = home.appendChild(document.createElement("div"));
  bar.className = "dispatch-action-bar";
  // The real bar hides by its display, as `dispatch-action-bar.ts`'s `hideBar` does.
  bar.style.display = preselected ? "flex" : "none";
  const driver: HostDriver = {};
  const range = document.createRange();
  range.selectNodeContents(text);
  const activations: string[] = [];
  for (const name of ["Comment", "Suggest", "Ask", "Define"]) {
    const button = bar.appendChild(document.createElement("button"));
    button.type = "button";
    button.textContent = name;
    button.addEventListener("click", () => {
      activations.push(name);
      if (name === "Define") driver.define?.(range);
    });
  }
  const hosts: (HTMLElement | null)[] = [];
  const editor = {
    setActionBarHost(host: HTMLElement | null) {
      hosts.push(host);
      (host ?? home).append(bar);
    },
  };
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-2/spec", `/issues/${issue.key}/spec`]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginProvider>
            <HostPage driver={driver} editor={editor} root={{ current: home }} />
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    activations,
    bar,
    client,
    driver,
    home,
    hosts,
    user: userEvent.setup(),
    viewport,
    async restore() {
      await act(async () => {
        view.unmount();
        viewport.restore();
        client.clear();
        await afterFrameAndTasks();
      });
      home.remove();
    },
  };
}

for (const close of ["Escape", "backdrop", "toggle", "desktop width", "browser Back"] as const) {
  test(`Review attaches its host inside the open popup and releases it in the ${close} closing commit`, async () => {
    const fixture = hostFixture();
    try {
      expect(fixture.bar.parentElement === fixture.home).toBe(true);
      await fixture.user.click(screen.getByRole("button", { name: /^Open review panel/ }));
      const popup = screen.getByRole("dialog", { name: "Review panel" });
      const layer = popup.querySelector<HTMLElement>("[data-review-action-bar-host]");
      if (layer === null) throw new Error("Review mounted no action-bar layer");
      expect(layer.className).toBe("contents");
      expect(layer.style.cssText).toBe("");
      expect(layer.closest('[data-testid="margin-sheet"]') === null).toBe(true);
      expect(fixture.hosts.at(-1) === layer).toBe(true);
      expect(fixture.bar.parentElement === layer).toBe(true);
      expect(fixture.bar.closest('[aria-hidden="true"], [data-base-ui-inert]') === null).toBe(true);

      if (close === "Escape") {
        await fixture.user.keyboard("{Escape}");
      } else if (close === "backdrop") {
        await fixture.user.click(screen.getByTestId("review-panel-backdrop"));
      } else if (close === "toggle") {
        await fixture.user.click(screen.getByRole("button", { name: /^Close review panel/ }));
      } else if (close === "desktop width") {
        act(() => fixture.viewport.resize(1280));
      } else {
        act(() => fixture.driver.navigate?.(-1));
      }
      // No frame, timer or wait after the closing act: null must precede removing the host.
      expect(fixture.hosts.at(-1)).toBeNull();
      expect(fixture.bar.parentElement === fixture.home).toBe(true);
      expect(document.querySelector("[data-review-action-bar-host]") === null).toBe(true);
    } finally {
      await fixture.restore();
    }
  });
}

test("a preselected bar joins Review's modal Tab cycle and its buttons can be activated with Enter and Space", async () => {
  const fixture = hostFixture();
  try {
    await fixture.user.click(screen.getByRole("button", { name: /^Open review panel/ }));
    const popup = screen.getByRole("dialog", { name: "Review panel" });
    for (const shift of [false, true]) {
      const reached = new Set<string>();
      for (let step = 0; step < 24; step += 1) {
        await fixture.user.tab({ shift });
        expect(popup.contains(document.activeElement)).toBe(true);
        const active = document.activeElement;
        if (active instanceof HTMLButtonElement && fixture.bar.contains(active)) {
          const label = active.textContent ?? "";
          reached.add(label);
          if (label !== "Define") await fixture.user.keyboard(shift ? " " : "{Enter}");
        }
      }
      expect([...reached].sort()).toEqual(["Ask", "Comment", "Define", "Suggest"]);
    }
    expect([...new Set(fixture.activations)].sort()).toEqual(["Ask", "Comment", "Suggest"]);
  } finally {
    await fixture.restore();
  }
});

test("Review without a selection keeps the bar out of its modal Tab cycle", async () => {
  const fixture = hostFixture({ preselected: false });
  try {
    await fixture.user.click(screen.getByRole("button", { name: /^Open review panel/ }));
    const popup = screen.getByRole("dialog", { name: "Review panel" });
    for (const shift of [false, true]) {
      for (let step = 0; step < 24; step += 1) {
        await fixture.user.tab({ shift });
        expect(popup.contains(document.activeElement)).toBe(true);
        expect(fixture.bar.contains(document.activeElement)).toBe(false);
      }
    }
  } finally {
    await fixture.restore();
  }
});

test("a nested Thread hides the hosted bar without releasing it, and Back restores the bar", async () => {
  const fixture = hostFixture();
  try {
    await fixture.user.click(screen.getByRole("button", { name: /^Open review panel/ }));
    const layer = fixture.hosts.at(-1);
    const card = await screen.findByTestId(`margin-comment-${comment.id}`);
    await fixture.user.click(within(card).getByRole("button", { expanded: false }));
    const thread = screen.getByRole("dialog", { name: "Thread" });
    await waitFor(() =>
      expect(within(thread).getByRole("textbox", { name: "Reply" })).toHaveFocus()
    );
    expect(fixture.hosts.at(-1) === layer).toBe(true);
    expect(fixture.bar.closest('[aria-hidden="true"], [data-base-ui-inert]') !== null).toBe(true);
    expect(screen.queryByRole("button", { name: "Suggest" })).toBeNull();
    await fixture.user.click(within(thread).getByRole("button", { name: "Back" }));
    expect(fixture.hosts.at(-1) === layer).toBe(true);
    expect(fixture.bar.closest('[aria-hidden="true"], [data-base-ui-inert]') === null).toBe(true);
    expect(screen.getByRole("button", { name: "Suggest" })).toBeInTheDocument();
  } finally {
    await fixture.restore();
  }
});

test("Review closing while a reply sends releases its host while the standalone Thread keeps the reply and its modal lock", async () => {
  const answer = Promise.withResolvers<Comment>();
  const send = spyOn(api, "createComment").mockImplementation(() => answer.promise);
  // The landed reply's refetches, as Margin.landing.test.tsx answers them.
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const listComments = spyOn(api, "listComments").mockResolvedValue([comment]);
  const fixture = hostFixture();
  try {
    await fixture.user.click(screen.getByRole("button", { name: /^Open review panel/ }));
    const card = await screen.findByTestId(`margin-comment-${comment.id}`);
    await fixture.user.click(within(card).getByRole("button", { expanded: false }));
    const thread = screen.getByRole("dialog", { name: "Thread" });
    const reply = within(thread).getByRole("textbox", { name: "Reply" });
    await fixture.user.type(reply, "Keep this pending reply");
    await fixture.user.click(within(thread).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
    const held = heldSends(fixture.client).get(marginReplySendKey(comment.id));
    if (held === undefined) throw new Error("the Thread has no pending reply");
    act(() => fixture.viewport.resize(900));
    expect(screen.queryByRole("dialog", { name: "Thread" })).toBeNull();
    await fixture.user.click(screen.getByRole("button", { name: /^Close review panel/ }));
    expect(fixture.hosts.at(-1)).toBeNull();
    act(() => fixture.viewport.resize(PHONE_WIDTH));
    const standalone = screen.getByRole("dialog", { name: "Thread" });
    const kept = within(standalone).getByRole("textbox", { name: "Reply" });
    await waitFor(() => expect(kept).toHaveFocus());
    expect(kept).toHaveValue("Keep this pending reply");
    expect(kept).toHaveAttribute("aria-disabled", "true");
    expect(standalone.closest('[aria-hidden="true"], [data-base-ui-inert]') === null).toBe(true);
    expect(document.body.style.overflowY).toBe("hidden");
    expect(heldSends(fixture.client).get(marginReplySendKey(comment.id))?.id).toBe(held.id);
    expect(send).toHaveBeenCalledTimes(1);
  } finally {
    await act(async () => {
      answer.resolve({ ...comment, anchor: null, id: "hosted-reply", reply_to: comment.id });
      await answer.promise;
    });
    await fixture.restore();
    send.mockRestore();
    getIssue.mockRestore();
    getInbox.mockRestore();
    listComments.mockRestore();
  }
});

for (const dismissal of ["Escape", "inside Review press"] as const) {
  test(`hosted Define keeps Review open on ${dismissal} and remains reachable inside the modal`, async () => {
    const definition: Definition = {
      agent: { state: "none" },
      artifact_id: "spec-artifact",
      ask_id: null,
      calls: null,
      created_at: "2026-10-08T00:00:00Z",
      definitions: [
        {
          words: "A retained selection",
          meaning: "The retained words.",
          links: ["https://example.com/meaning"],
        },
      ],
      id: "review-definition",
      inputs: null,
      person: "alice",
      version: null,
      words: ["A retained selection"],
    };
    const define = spyOn(api, "defineWords").mockResolvedValue(definition);
    const fixture = hostFixture();
    try {
      await fixture.user.click(screen.getByRole("button", { name: /^Open review panel/ }));
      await fixture.user.click(screen.getByRole("button", { name: "Define" }));
      const popup = await screen.findByRole("dialog", {
        name: "What “A retained selection” means",
      });
      expect(await within(popup).findByText("The retained words.")).toBeTruthy();
      expect(popup.closest("[data-review-action-bar-host]") !== null).toBe(true);
      expect(popup.closest('[aria-hidden="true"], [data-base-ui-inert]') === null).toBe(true);
      const link = within(popup).getByRole("link");
      // The portaled answer is in Review's focus extent, not in the inert document.
      act(() => link.focus());
      expect(link).toHaveFocus();
      if (dismissal === "Escape") {
        // Define takes no initial focus; Escape must also work while focus remains in Review.
        const close = screen.getByRole("button", { name: /^Close review panel/ });
        act(() => close.focus());
        await fixture.user.keyboard("{Escape}");
      } else {
        await fixture.user.click(screen.getByRole("tab", { name: "Comments" }));
      }
      expect(
        screen.queryByRole("dialog", { name: "What “A retained selection” means" })
      ).toBeNull();
      expect(screen.getByRole("dialog", { name: "Review panel" })).toBeInTheDocument();
      expect(define).toHaveBeenCalledTimes(1);
    } finally {
      await fixture.restore();
      define.mockRestore();
    }
  });
}

test("an old layer ref or document release cannot reset a newer document's host", async () => {
  const fixture = hostFixture();
  const oldLayer = document.body.appendChild(document.createElement("div"));
  const nextLayer = document.body.appendChild(document.createElement("div"));
  const firstCalls: (HTMLElement | null)[] = [];
  const nextCalls: (HTMLElement | null)[] = [];
  let releaseOld: (() => void) | undefined;
  let releaseNext: (() => void) | undefined;
  let unregisterFirst: (() => void) | undefined;
  let unregisterNext: (() => void) | undefined;
  try {
    const margin = fixture.driver.margin;
    if (margin === undefined) throw new Error("the margin did not mount");
    act(() => {
      releaseOld = margin.attachActionBarHost(oldLayer);
      unregisterFirst = margin.registerActionBar({
        setActionBarHost: (host) => void firstCalls.push(host),
      });
    });
    expect(firstCalls.at(-1) === oldLayer).toBe(true);
    act(() => {
      unregisterFirst?.();
      releaseNext = margin.attachActionBarHost(nextLayer);
      unregisterNext = margin.registerActionBar({
        setActionBarHost: (host) => void nextCalls.push(host),
      });
    });
    expect(firstCalls.at(-1)).toBeNull();
    expect(nextCalls.at(-1) === nextLayer).toBe(true);
    const calls = nextCalls.length;
    act(() => {
      releaseOld?.();
      unregisterFirst?.();
    });
    expect(nextCalls).toHaveLength(calls);
    act(() => releaseNext?.());
    expect(nextCalls.at(-1)).toBeNull();
  } finally {
    act(() => {
      unregisterFirst?.();
      unregisterNext?.();
      releaseOld?.();
      releaseNext?.();
    });
    await fixture.restore();
    oldLayer.remove();
    nextLayer.remove();
  }
});
