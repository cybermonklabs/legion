import { afterEach, expect, spyOn } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { appQueryClient } from "../../__tests__/app-query-client";
import { answerDoneReads, doneIssues } from "../../__tests__/done-reads";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { test } from "../../__tests__/unmounting-test";
import { KeymapProvider } from "../../components/KeymapProvider";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import * as resilience from "../shell/DeploymentResilience";
import { ProjectPage } from "./ProjectPage";

const load = resilience.importWhenOnline;
const arrives = Promise.withResolvers<void>();
const code = spyOn(resilience, "importWhenOnline").mockImplementation(async (part) => {
  await arrives.promise;
  return load(part);
});

afterEach(() => code.mockRestore());

test("the tab Done pressed before the table's code is there hands the focus to Back to inbox when Dispatch refuses its first read", async () => {
  const server = answerDoneReads({ issues: doneIssues(3) });
  const stopFixup = emulateChromiumFocusFixup();
  server.access = { status: 403 };
  render(
    <MemoryRouter initialEntries={["/projects/CORE/issues"]}>
      <QueryClientProvider client={appQueryClient()}>
        <KeymapProvider>
          <ProjectPage />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>,
    { container: document.body.appendChild(document.createElement("main")) }
  );
  try {
    const done = await screen.findByRole("tab", { name: /^Done/ });
    act(() => done.focus());
    await userEvent.setup().keyboard("{Enter}");
    for (let frame = 0; frame < 4; frame += 1) await afterFrameAndTasks();
    expect(screen.getByText("Loading issues…")).toBeVisible();
    expect(done).toHaveFocus();

    arrives.resolve();
    const back = await screen.findByRole("link", { name: "Back to inbox" });
    await afterFrameAndTasks();
    expect(back).toHaveFocus();
  } finally {
    arrives.resolve();
    stopFixup();
  }
});
