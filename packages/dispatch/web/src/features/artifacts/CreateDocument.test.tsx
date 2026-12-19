import { expect, jest, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { jump, realClock } from "../../__tests__/fake-clock";
import { keptWrites } from "../../__tests__/kept-sends-harness";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { SEND_DEADLINE_MS, SendStoppedError } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { renderWith } from "./artifact-upload-fixture";
import { CreateDocument } from "./CreateDocument";

test("a stopped write stays kept after the new-document form's Cancel, and Pending changes shows it with Retry and Discard", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const attempt = Promise.withResolvers<never>();
  const upload = spyOn(api, "uploadArtifact").mockImplementation((_owner, _input, bounds) => {
    bounds?.sent?.({
      body: { name: "Design" },
      method: "POST",
      path: "/api/v1/issues/CORE-1/artifacts",
    });
    return attempt.promise;
  });
  const view = renderWith(
    <MemoryRouter>
      <CreateDocument documents={[]} owner={{ issue: "CORE-1" }} />
    </MemoryRouter>
  );
  try {
    await user.click(screen.getByRole("button", { name: "New document" }));
    const form = within(screen.getByRole("form", { name: "New document" }));
    await user.type(form.getByRole("textbox", { name: "Title" }), "Design");
    await user.click(form.getByRole("button", { name: "Create" }));
    await jump(SEND_DEADLINE_MS + 1_000);
    const writes = writesOf(view.queryClient);
    const [late] = writes.rows();
    if (late?.status !== "late") throw new Error("The create did not go late");
    act(() => expect(writes.stop(late.id)).toBe(true));
    await act(async () => attempt.reject(new ApiError(503, { error: "Unavailable" })));
    await jump(0);

    // Read the store before mounting Pending changes: a build that drops the inline stop
    // must fail here, not while rendering the indicator.
    expect(writes.rows()).toMatchObject([
      { label: "New document Design", refusal: expect.any(SendStoppedError), status: "refused" },
    ]);
    expect(keptWrites()).toEqual([`dispatch.write:${late.key}`]);
    expect(form.getByRole("alert")).toHaveTextContent("the document “Design”");
    const indicator = render(
      <QueryClientProvider client={view.queryClient}>
        <PendingWritesIndicator />
      </QueryClientProvider>
    );
    try {
      await user.click(form.getByRole("button", { name: "Cancel" }));
      expect(screen.queryByRole("form", { name: "New document" })).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: "New document" })).toBeVisible();
      const pending = within(indicator.getByRole("region", { name: "Pending changes" }));
      expect(pending.getByRole("listitem")).toHaveTextContent("New document Design");
      expect(pending.getByRole("button", { name: "Retry" })).toBeVisible();
      expect(pending.getByRole("button", { name: "Discard" })).toBeVisible();
    } finally {
      indicator.unmount();
    }
  } finally {
    view.unmount();
    upload.mockRestore();
    realClock();
  }
});
