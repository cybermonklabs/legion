import { expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { answerRequests } from "../../../__tests__/network";
import { whoAmIQuery } from "../../../api/queries";
import { DispatchQueryClient } from "../../../api/query-client";
import { issue } from "../../margin/margin-fixture";
import { CheckInFoot } from "./CheckInFoot";
import { QuestionDialog } from "./QuestionDialog";
import { DEFAULT_PROMPT } from "./words";

const FORM_NOTE =
  "Left empty, the agent fills in the standard report form. Your own words come above the form.";

const checkIn = {
  id: "check-in-1",
  interval_hours: 4,
  mark: { kind: "", since: null },
  next_due_at: "2027-01-01T16:00:00Z",
  now: "2027-01-01T12:00:00Z",
  owner: "alice",
  prompt: DEFAULT_PROMPT,
  session_id: "planner",
  session_title: "Release bot",
  state: "active",
  thread_id: "comment-1",
} as const;

function drawDialog(prompt: string) {
  const saved: string[] = [];
  let closed = 0;
  const dialog = (stored: string) => (
    <QuestionDialog
      onCancel={() => {
        closed += 1;
      }}
      onSave={(text) => saved.push(text)}
      pending={false}
      prompt={stored}
      restoreFocusTo={() => undefined}
    />
  );
  const view = render(dialog(prompt));
  return {
    box: screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Question" }),
    closed: () => closed,
    read: (stored: string) => view.rerender(dialog(stored)),
    saved,
    user: userEvent.setup(),
    view,
  };
}

test("a check-in of the old default prompt shows an empty question and says that the agent fills in the standard form", async () => {
  for (const stored of [DEFAULT_PROMPT, ` ${DEFAULT_PROMPT}\n`]) {
    const { box, closed, saved, user, view } = drawDialog(stored);
    expect(box.value).toBe("");
    expect(screen.getByText(FORM_NOTE)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Use the usual question" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect({ closed: closed(), saved }).toEqual({ closed: 1, saved: [] });
    view.unmount();
  }
});

test("a person's own words stay in the question, and emptying them saves the default prompt", async () => {
  const { box, closed, saved, user, view } = drawDialog("Name the pull requests.");
  expect(box.value).toBe("Name the pull requests.");
  expect(screen.getByText(FORM_NOTE)).toBeTruthy();
  await user.click(screen.getByRole("button", { name: "Save" }));
  expect({ closed: closed(), saved }).toEqual({ closed: 1, saved: [] });
  await user.clear(box);
  await user.click(screen.getByRole("button", { name: "Save" }));
  expect({ closed: closed(), saved }).toEqual({ closed: 1, saved: [DEFAULT_PROMPT] });
  view.unmount();
});

test("a question of only spaces saves nothing where the person typed nothing", async () => {
  const { box, closed, saved, user, view } = drawDialog("   ");
  expect(box.value).toBe("");
  await user.type(box, "x");
  await user.clear(box);
  await user.click(screen.getByRole("button", { name: "Save" }));
  expect({ closed: closed(), saved }).toEqual({ closed: 1, saved: [] });
  view.unmount();
});

test("a draft typed while the question changed elsewhere is kept, and Save waits for the person's choice", async () => {
  const { box, closed, read, saved, user, view } = drawDialog(DEFAULT_PROMPT);
  await user.type(box, "Name the pull requests.");
  read("Say what shipped.");
  expect(box.value).toBe("Say what shipped.");
  const notice = screen.getByRole("alert", { name: "Question, changed elsewhere" });
  expect(notice.textContent).toBe(
    "This was changed elsewhere while you wrote. Your text:Name the pull requests.Use my textKeep the new text"
  );
  expect(box.getAttribute("aria-describedby")).toContain(notice.id);
  await user.click(screen.getByRole("button", { name: "Save" }));
  expect({ closed: closed(), saved }).toEqual({ closed: 0, saved: [] });
  await user.click(screen.getByRole("button", { name: "Use my text" }));
  expect(box.value).toBe("Name the pull requests.");
  expect(screen.queryByRole("alert")).toBeNull();
  await user.click(screen.getByRole("button", { name: "Save" }));
  expect({ closed: closed(), saved }).toEqual({ closed: 0, saved: ["Name the pull requests."] });
  view.unmount();
});

test("typing while the notice stands cannot reach Save after Keep the new text", async () => {
  const { box, closed, read, saved, user, view } = drawDialog(DEFAULT_PROMPT);
  await user.type(box, "Name the pull requests.");
  read("Say what shipped.");
  const readOnly = box.readOnly;
  await user.type(box, " And more.");
  const typedInto = box.value;
  await user.click(screen.getByRole("button", { name: "Keep the new text" }));
  const kept = { box: box.value, readOnly: box.readOnly };
  await user.click(screen.getByRole("button", { name: "Save" }));
  expect({ closed: closed(), kept, readOnly, saved, typedInto }).toEqual({
    closed: 1,
    kept: { box: "Say what shipped.", readOnly: false },
    readOnly: true,
    saved: [],
    typedInto: "Say what shipped.",
  });
  view.unmount();
});

test("typing while the notice stands is not dropped unseen by Use my text", async () => {
  const { box, closed, read, saved, user, view } = drawDialog(DEFAULT_PROMPT);
  await user.type(box, "Name the pull requests.");
  read("Say what shipped.");
  await user.type(box, " And more.");
  const typedInto = box.value;
  const notice = screen.getByRole("alert", { name: "Question, changed elsewhere" }).textContent;
  await user.click(screen.getByRole("button", { name: "Use my text" }));
  const used = { box: box.value, readOnly: box.readOnly };
  await user.click(screen.getByRole("button", { name: "Save" }));
  expect({ closed: closed(), notice, saved, typedInto, used }).toEqual({
    closed: 0,
    notice: expect.stringContaining("Your text:Name the pull requests."),
    saved: ["Name the pull requests."],
    typedInto: "Say what shipped.",
    used: { box: "Name the pull requests.", readOnly: false },
  });
  view.unmount();
});

test("keeping the new question drops the draft, and Save then writes nothing", async () => {
  const { box, closed, read, saved, user, view } = drawDialog("Name the pull requests.");
  await user.type(box, " Give links.");
  read("Say what shipped.");
  await user.click(screen.getByRole("button", { name: "Keep the new text" }));
  expect({ alert: screen.queryByRole("alert"), box: box.value }).toEqual({
    alert: null,
    box: "Say what shipped.",
  });
  await user.click(screen.getByRole("button", { name: "Save" }));
  expect({ closed: closed(), saved }).toEqual({ closed: 1, saved: [] });
  view.unmount();
});

test("a draft that the new question already matches is no change, and no notice shows", async () => {
  const { box, closed, read, saved, user, view } = drawDialog(DEFAULT_PROMPT);
  await user.type(box, "Say what shipped.");
  read("Say what shipped.");
  expect({ alert: screen.queryByRole("alert"), box: box.value }).toEqual({
    alert: null,
    box: "Say what shipped.",
  });
  await user.click(screen.getByRole("button", { name: "Save" }));
  expect({ closed: closed(), saved }).toEqual({ closed: 1, saved: [] });
  view.unmount();
});

function drawFoot(prompt: string) {
  const sent: unknown[] = [];
  answerRequests(
    http.patch(`/api/v2/issues/${issue.key}`, async ({ request }) => {
      sent.push(await request.json());
      return Response.json({ ...issue, check_in: { ...checkIn, prompt: DEFAULT_PROMPT } });
    }),
    http.get(`/api/v2/issues/${issue.key}`, () =>
      Response.json({ ...issue, check_in: { ...checkIn, prompt: DEFAULT_PROMPT } })
    )
  );
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const foot = (stored: string) => (
    <QueryClientProvider client={client}>
      <CheckInFoot checkIn={{ ...checkIn, prompt: stored }} issueKey={issue.key} />
    </QueryClientProvider>
  );
  const view = render(foot(prompt));
  const user = userEvent.setup();
  return {
    async open() {
      const trigger = view.container.querySelector<HTMLButtonElement>(
        '[data-check-in-foot="menu"] button'
      );
      if (trigger === null) throw new Error("the check-in foot draws no menu");
      await user.click(trigger);
      await user.click(await screen.findByRole("menuitem", { name: "Edit the question…" }));
      return screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Question" });
    },
    read: (stored: string) => view.rerender(foot(stored)),
    async unmount() {
      view.unmount();
      client.clear();
    },
    sent,
    user,
  };
}

test("a question saved elsewhere after the dialog opened on the default is shown, and an untouched Save writes nothing", async () => {
  const foot = drawFoot(DEFAULT_PROMPT);
  try {
    const box = await foot.open();
    expect(box.value).toBe("");
    foot.read("Name the pull requests.");
    expect(box.value).toBe("Name the pull requests.");
    await foot.user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("textbox", { name: "Question" })).toBeNull());
    expect(foot.sent).toEqual([]);
  } finally {
    await foot.unmount();
  }
});

test("a stored question of only spaces is not replaced by the default on an untouched Save", async () => {
  const foot = drawFoot("   ");
  try {
    const box = await foot.open();
    expect(box.value).toBe("");
    await foot.user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("textbox", { name: "Question" })).toBeNull());
    expect(foot.sent).toEqual([]);
  } finally {
    await foot.unmount();
  }
});

test("emptying a question that the person wrote saves the default prompt", async () => {
  const foot = drawFoot("Name the pull requests.");
  try {
    const box = await foot.open();
    await foot.user.clear(box);
    await foot.user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(foot.sent).toEqual([{ check_in: { prompt: DEFAULT_PROMPT } }]));
  } finally {
    await foot.unmount();
  }
});
