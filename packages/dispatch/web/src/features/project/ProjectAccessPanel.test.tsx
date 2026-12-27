import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { expectKept, noAnswer } from "../../__tests__/kept-page";
import { api } from "../../api/client";
import type { ProjectAccess } from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { ProjectAccessPanel } from "./ProjectAccessPanel";

const publicAccess: ProjectAccess = {
  groups: [],
  not_signed_in: [],
  owner: "alice",
  people: ["guest@example.com"],
  project: "CORE",
  slack_channels: [],
  slack_channels_changed_at: null,
  visibility: "public",
};

test("Private project keeps the focus, and the page, when the read after it gets no answer", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const getProjectAccess = spyOn(api, "getProjectAccess")
    .mockResolvedValueOnce(publicAccess)
    .mockReturnValueOnce(Promise.withResolvers<ProjectAccess>().promise)
    .mockRejectedValue(noAnswer());
  const answer = Promise.withResolvers<ProjectAccess>();
  const putProjectAccess = spyOn(api, "putProjectAccess").mockReturnValue(answer.promise);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={queryClient}>
        <ProjectAccessPanel project="CORE" />
      </QueryClientProvider>
    );
    const pressed = await screen.findByRole("switch", { name: "Private project" });
    await act(async () => {
      void queryClient.invalidateQueries({ exact: true, queryKey: ["project-access", "CORE"] });
    });
    expect(getProjectAccess).toHaveBeenCalledTimes(2);

    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(putProjectAccess).toHaveBeenCalledTimes(1));
    await act(async () => answer.resolve({ ...publicAccess, visibility: "private" }));
    await screen.findByText("Could not refresh the project access. Showing what was last loaded.");
    await afterFrameAndTasks();
    expectKept("the project access", pressed, "Private project");
    expect(pressed).toBeChecked();
  } finally {
    cleanup();
    queryClient.clear();
    stopFocusFixup();
    getProjectAccess.mockRestore();
    putProjectAccess.mockRestore();
  }
});
