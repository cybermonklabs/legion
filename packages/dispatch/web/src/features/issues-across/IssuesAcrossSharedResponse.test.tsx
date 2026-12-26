import { afterEach, expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, screen, waitFor } from "@testing-library/react";
import { http } from "msw";
import { answerRequests } from "../../__tests__/network";
import type { IssueSummary } from "../../api/types";
import { renderApp } from "../../app-sign-out-fixture";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { issue } from "./issues-across-fixture";

const ALICE_PREVIEW = userPreferenceStorageKey("alice", "issues.across");

afterEach(() => {
  cleanup();
  window.localStorage.removeItem(ALICE_PREVIEW);
});

const named = { event_head: "0", kind: "user" as const, login: "alice" };

function rows(from: number, count: number): IssueSummary[] {
  return Array.from({ length: count }, (_, index) => issue(`AA-${from + index}`));
}

/**
 * The server counts the issues a reader may see, and the page says what the server says. When the
 * answer holds fewer rows than its own count - a shared list whose hidden rows were taken out
 * after the count - the page must stop reading rather than ask for a page that can never arrive.
 */
test("a count larger than the rows a reader may see stops the list instead of reading for ever", async () => {
  window.localStorage.setItem(ALICE_PREVIEW, "on");
  const offsets: string[] = [];
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      const offset = new URL(request.url).searchParams.get("offset") ?? "";
      offsets.push(offset);
      // The count says 150; only 100 rows are ever answered, and the second page is empty.
      const items = offset === "0" ? rows(1, 100) : [];
      return Response.json({ items, limit: 100, offset: Number(offset), total: 150 });
    })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const app = renderApp({ at: "/issues", queryClient, whoAmI: async () => named });
  try {
    expect(await screen.findByText("Showing 100 of 150 open issues in board order.")).toBeVisible();
    const press = await screen.findByRole("button", { name: "Show more" });
    await act(async () => {
      press.click();
    });
    await waitFor(() => expect(offsets).toEqual(["0", "100"]));
    // The empty answer ends the list: it asks for no further page, however large the count is,
    // and it stops naming a count of issues the reader cannot reach.
    await waitFor(() => expect(screen.queryByRole("button", { name: "Show more" })).toBeNull());
    expect(offsets).toEqual(["0", "100"]);
    expect(await screen.findByText("100 open issues in board order.")).toBeVisible();
    expect(screen.queryByText(/of 150/)).toBeNull();
  } finally {
    app.teardown();
  }
});

/** A reader who loses access part way through keeps their own rows and is told, not shown more. */
test("a refusal of the next page keeps the rows already read and offers the reader a retry", async () => {
  window.localStorage.setItem(ALICE_PREVIEW, "on");
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      const offset = new URL(request.url).searchParams.get("offset") ?? "";
      if (offset !== "0") {
        return Response.json({ code: "FORBIDDEN", error: "No longer a member" }, { status: 403 });
      }
      return Response.json({ items: rows(1, 100), limit: 100, offset: 0, total: 150 });
    })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const app = renderApp({ at: "/issues", queryClient, whoAmI: async () => named });
  try {
    expect(await screen.findByText("Showing 100 of 150 open issues in board order.")).toBeVisible();
    const press = await screen.findByRole("button", { name: "Show more" });
    await act(async () => {
      press.click();
    });
    expect(await screen.findByRole("button", { name: "Retry" })).toBeVisible();
    // The reader's own rows stay, and the refusal is said once.
    expect(screen.getByText("Showing 100 of 150 open issues in board order.")).toBeVisible();
  } finally {
    app.teardown();
  }
});
