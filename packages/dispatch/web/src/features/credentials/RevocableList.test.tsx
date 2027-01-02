import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { everyRow } from "@legion/contracts/whole-list";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the two presses below land in one synchronous act, which user-event's awaited interactions cannot do
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { expectWords, heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import {
  expectNothingActsAtOnce,
  expectReplaced,
  noAnswer,
  refusal as notYours,
} from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { TABLE_SHELL } from "../../__tests__/table-shell";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedWriteNote } from "../writes/keyed-write";
import { writesOf } from "../writes/useWrites";
import { GrantsSection } from "./GrantsSection";
import { MachineLoginsSection } from "./MachineLoginsSection";
import { SignInsSection } from "./SignInsSection";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

interface Section {
  empty: string;
  heading: string;
  name: string;
  refusal: string;
  rowId: string;
  section: () => ReactNode;
  stub: (revoke: (id: string) => Promise<void>) => {
    holdList: () => () => void;
    clearList: () => void;
    listAgain: () => void;
    readList: (read: Promise<never>) => void;
    revokeCalls: () => unknown[][];
    restore: () => void;
  };
}

const sections: Section[] = [
  {
    empty: "No live grants.",
    heading: "Live grants",
    name: "the grant of WORKER_TOKEN to session · box-1 · ada@example.com",
    refusal: "only the grant's approver or the person its session acts for may revoke it",
    rowId: "grant-1",
    section: () => <GrantsSection />,
    stub: (revoke) => {
      const list = spyOn(api, "getCredentialGrants").mockResolvedValue([
        {
          approver: null,
          created_at: "2026-10-03T12:05:00Z",
          decided_by: null,
          enrollment: {
            kind: "session",
            operator: "ada@example.com",
            runtime_id: "box-1",
            slot: null,
          },
          expires_at: "2026-10-03T13:05:00Z",
          grant_id: "grant-1",
          granted: "automatic",
          names: ["WORKER_TOKEN"],
          record_id: null,
        },
      ]);
      const spy = spyOn(api, "revokeCredentialGrant").mockImplementation(revoke);
      return {
        clearList: () => list.mockResolvedValue([]),
        holdList: () => {
          const read = Promise.withResolvers<[]>();
          list.mockReturnValue(read.promise);
          return () => read.resolve([]);
        },
        listAgain: () => list.mockReturnValue(list.mock.results[0]?.value as never),
        readList: (read) => list.mockReturnValue(read),
        restore: () => {
          list.mockRestore();
          spy.mockRestore();
        },
        revokeCalls: () => spy.mock.calls,
      };
    },
  },
  {
    empty: "No live machine logins.",
    heading: "Live logins",
    name: "the machine login for devbox.example.com",
    refusal: "only the person who approved a person's machine login may revoke it",
    rowId: "cred-devbox",
    section: () => <MachineLoginsSection />,
    stub: (revoke) => {
      const list = spyOn(api, "getMachineLogins").mockResolvedValue([
        {
          approved_by: "ada@example.com",
          credential_id: "cred-devbox",
          dispatch_scopes: null,
          expired: false,
          expires_at: "2026-10-10T12:00:00Z",
          host: "devbox.example.com",
          issued_at: "2026-10-03T12:00:00Z",
          person: null,
          reason: "",
          service: null,
          subject: null,
        },
      ]);
      const spy = spyOn(api, "revokeMachineLogin").mockImplementation(revoke);
      return {
        clearList: () => list.mockResolvedValue([]),
        holdList: () => {
          const read = Promise.withResolvers<[]>();
          list.mockReturnValue(read.promise);
          return () => read.resolve([]);
        },
        listAgain: () => list.mockReturnValue(list.mock.results[0]?.value as never),
        readList: (read) => list.mockReturnValue(read),
        restore: () => {
          list.mockRestore();
          spy.mockRestore();
        },
        revokeCalls: () => spy.mock.calls,
      };
    },
  },
  {
    empty: "No sign-ins.",
    heading: "Sign-ins",
    name: "your sign-in on devbox.example.com",
    refusal: "only the person a sign-in is of may revoke it",
    rowId: "signin-1",
    section: () => <SignInsSection />,
    stub: (revoke) => {
      const list = spyOn(api, "getSignIns").mockResolvedValue([
        {
          approve: false,
          created_at: "2026-10-03T12:00:00Z",
          last_used_at: "2026-10-03T12:30:00Z",
          machine: "devbox.example.com",
          signin_id: "signin-1",
          thumbprint: "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs",
        },
      ]);
      const spy = spyOn(api, "revokeSignIn").mockImplementation(revoke);
      return {
        clearList: () => list.mockResolvedValue([]),
        holdList: () => {
          const read = Promise.withResolvers<[]>();
          list.mockReturnValue(read.promise);
          return () => read.resolve([]);
        },
        listAgain: () => list.mockReturnValue(list.mock.results[0]?.value as never),
        readList: (read) => list.mockReturnValue(read),
        restore: () => {
          list.mockRestore();
          spy.mockRestore();
        },
        revokeCalls: () => spy.mock.calls,
      };
    },
  },
];

async function renderSection(section: Section): Promise<HTMLElement> {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  await act(async () => {
    render(<QueryClientProvider client={queryClient}>{section.section()}</QueryClientProvider>);
  });
  const region = within(await screen.findByRole("region", { name: section.heading }));
  return region.findByRole("button", { name: "Revoke" });
}

const signIn = {
  created_at: "2026-10-03T12:00:00Z",
  last_used_at: "2026-10-03T12:30:00Z",
  thumbprint: "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs",
};
const twoSignIns = [
  { ...signIn, approve: true, machine: "first.example.com", signin_id: "signin-1" },
  { ...signIn, approve: false, machine: "second.example.com", signin_id: "signin-2" },
];

test("a sign-in holding approve is marked, and one without is not", async () => {
  const list = spyOn(api, "getSignIns").mockResolvedValue(twoSignIns);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={queryClient}>
        <SignInsSection />
      </QueryClientProvider>
    );
    const marked = within(await screen.findByRole("row", { name: /first\.example\.com/ }));
    const ordinary = within(screen.getByRole("row", { name: /second\.example\.com/ }));
    expect(marked.getByRole("cell", { name: "approve" })).toBeInTheDocument();
    expect(ordinary.queryByRole("cell", { name: "approve" })).not.toBeInTheDocument();
  } finally {
    cleanup();
    list.mockRestore();
  }
});

test("while one sign-in is revoked only its Revoke says so, and Revoke of the other is held with its own words", async () => {
  const user = userEvent.setup();
  const list = spyOn(api, "getSignIns").mockResolvedValue(twoSignIns);
  const out = Promise.withResolvers<void>();
  const revoke = spyOn(api, "revokeSignIn").mockReturnValue(out.promise);
  const confirm = spyOn(window, "confirm").mockReturnValue(true);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={queryClient}>
        <SignInsSection />
      </QueryClientProvider>
    );
    const first = within(await screen.findByRole("row", { name: /first\.example\.com/ }));
    const second = within(screen.getByRole("row", { name: /second\.example\.com/ }));
    const pressed = first.getByRole("button", { name: "Revoke" });
    const other = second.getByRole<HTMLButtonElement>("button", { name: "Revoke" });
    await user.click(pressed);
    await waitFor(() => expect(revoke).toHaveBeenCalledWith("signin-1", keyedAttempt));
    expectWords(pressed, { words: "Revoking…" });
    expect(heldNotDisabled(other, "Revoke of second.example.com")).toBe(true);
    expectWords(other, { words: "Revoke" });
  } finally {
    await act(async () => out.resolve());
    cleanup();
    queryClient.clear();
    confirm.mockRestore();
    revoke.mockRestore();
    list.mockRestore();
  }
});

test("Sign-ins: declining confirmation keeps the sign-in, and accepting a later press revokes it", async () => {
  const section = sections.find((entry) => entry.heading === "Sign-ins");
  if (section === undefined) throw new Error("the Sign-ins behavior fixture is missing");
  const user = userEvent.setup();
  const stubs = section.stub(async () => stubs.clearList());
  const confirm = spyOn(window, "confirm").mockReturnValueOnce(false).mockReturnValueOnce(true);
  try {
    const button = await renderSection(section);
    const row = button.closest("tr");
    expect(row).toBeInTheDocument();
    const region = within(screen.getByRole("region", { name: section.heading }));
    const description = region.getByText(/Every machine you have signed in on with/);
    expect(description.textContent).not.toContain("`");
    expect(within(description).getByText("agent-secrets login").tagName).toBe("CODE");

    await user.click(button);
    expect(confirm).toHaveBeenCalledTimes(1);
    const question = String(confirm.mock.calls[0]?.[0]);
    expect(question).not.toContain("`");
    expect(question).toContain("“agent-secrets login”");
    expect(stubs.revokeCalls()).toEqual([]);
    expect(row).toBeInTheDocument();

    await user.click(button);
    expect(confirm).toHaveBeenCalledTimes(2);
    expect(stubs.revokeCalls()).toEqual([[section.rowId, keyedAttempt]]);
    expect(await region.findByText(section.empty)).toBeInTheDocument();
    expect(row).not.toBeInTheDocument();
  } finally {
    cleanup();
    confirm.mockRestore();
    stubs.restore();
  }
});

for (const section of sections) {
  test(`${section.heading}: Revoke, held while its revoke is out, says so, keeps the focus, and a second press sends nothing`, async () => {
    const user = userEvent.setup();
    const out = Promise.withResolvers<void>();
    const stubs = section.stub(() => out.promise);
    const confirm = spyOn(window, "confirm").mockReturnValue(true);
    try {
      const button = await renderSection(section);
      await pressHeld(user, button, {
        busy: { words: "Revoking…" },
        name: "Revoke",
        sent: () => stubs.revokeCalls().length,
      });
      expect(button).toHaveAttribute("aria-busy", "true");
      expect(stubs.revokeCalls()).toEqual([[section.rowId, keyedAttempt]]);

      await act(async () => out.resolve());
      const region = within(screen.getByRole("region", { name: section.heading }));
      await waitFor(() =>
        expect(region.getByRole("button", { name: "Revoke" })).not.toHaveAttribute("aria-disabled")
      );
    } finally {
      cleanup();
      confirm.mockRestore();
      stubs.restore();
    }
  });

  test(`${section.heading}: Revoke hands the focus on once its write lands`, async () => {
    const user = userEvent.setup();
    const write = Promise.withResolvers<void>();
    const stubs = section.stub(() => write.promise);
    const confirm = spyOn(window, "confirm").mockReturnValue(true);
    const stopFixup = emulateChromiumFocusFixup();
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      render(
        <QueryClientProvider client={queryClient}>
          {}
          <main>
            <button type="button">Settings sections</button>
            {section.section()}
          </main>
        </QueryClientProvider>
      );
      const pressed = await screen.findByRole("button", { name: "Revoke" });
      act(() => pressed.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(stubs.revokeCalls()).toHaveLength(1));
      const answerList = stubs.holdList();
      await act(async () => write.resolve());
      await afterFrameAndTasks();
      await act(async () => answerList());
      await screen.findByText(section.empty);
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(
        screen.getByRole("button", { name: "Settings sections" })
      );
    } finally {
      cleanup();
      queryClient.clear();
      stopFixup();
      confirm.mockRestore();
      stubs.restore();
    }
  });

  test.each([403, 404])(
    `${section.heading}: Revoke hands the focus to the error's place when Dispatch answers the read after it with %i, and to nothing that acts at once when the list answers`,
    async (status) => {
      const user = userEvent.setup();
      const write = Promise.withResolvers<void>();
      const read = Promise.withResolvers<never>();
      const stubs = section.stub(() => write.promise);
      const confirm = spyOn(window, "confirm").mockReturnValue(true);
      const stopFixup = emulateChromiumFocusFixup();
      const queryClient = new DispatchQueryClient({
        defaultOptions: { queries: { retry: false } },
      });
      try {
        render(
          <QueryClientProvider client={queryClient}>
            <main>
              <button type="button">Settings sections</button>
              {section.section()}
            </main>
          </QueryClientProvider>
        );
        const pressed = await screen.findByRole("button", { name: "Revoke" });
        stubs.readList(read.promise);
        act(() => pressed.focus());
        await user.keyboard("{Enter}");
        await waitFor(() => expect(stubs.revokeCalls()).toHaveLength(1));
        await afterFrameAndTasks();
        await afterFrameAndTasks();
        await act(async () => write.resolve());
        await afterFrameAndTasks();
        await afterFrameAndTasks();
        await act(async () => read.reject(new ApiError(status, { error: "not yours" })));
        const error = await screen.findByText(/^Couldn't load /);
        await afterFrameAndTasks();
        expectReplaced(error.textContent ?? "");
        stubs.listAgain();
        await act(async () => void queryClient.invalidateQueries());
        await screen.findByRole("button", { name: "Revoke" });
        await afterFrameAndTasks();
        expectNothingActsAtOnce();
        await user.keyboard(" ");
        expect(stubs.revokeCalls()).toHaveLength(1);
      } finally {
        cleanup();
        queryClient.clear();
        stopFixup();
        confirm.mockRestore();
        stubs.restore();
      }
    }
  );

  test(`${section.heading}: a double press before the button is held sends one revoke`, async () => {
    jest.useFakeTimers();
    const out = Promise.withResolvers<void>();
    const stubs = section.stub(() => out.promise);
    const confirm = spyOn(window, "confirm").mockReturnValue(true);
    try {
      const button = await renderSection(section);
      act(() => {
        // Two presses in one task: user-event waits between its events, so it cannot make them.
        fireEvent.click(button);
        // The second press before React re-renders and holds the button.
        fireEvent.click(button);
      });
      await tick(0);
      expect(stubs.revokeCalls()).toEqual([[section.rowId, keyedAttempt]]);
      out.resolve();
    } finally {
      realClock();
      cleanup();
      confirm.mockRestore();
      stubs.restore();
    }
  });

  test(`${section.heading}: a refused revoke shows the broker's refusal, and its button says Revoke again`, async () => {
    const user = userEvent.setup();
    const stubs = section.stub(async () => {
      throw new ApiError(403, { code: "NOT_APPROVER", error: section.refusal });
    });
    const confirm = spyOn(window, "confirm").mockReturnValue(true);
    try {
      const button = await renderSection(section);
      await user.click(button);
      expect(
        await screen.findByText(`Couldn't revoke ${section.name} — ${section.refusal}`)
      ).toBeDefined();
      expectWords(button, { words: "Revoke" });
    } finally {
      cleanup();
      confirm.mockRestore();
      stubs.restore();
    }
  });

  test(`${section.heading}: a refused revoke's line goes once its row leaves the list`, async () => {
    const user = userEvent.setup();
    const stubs = section.stub(async () => {
      throw new ApiError(403, { code: "NOT_APPROVER", error: section.refusal });
    });
    const confirm = spyOn(window, "confirm").mockReturnValue(true);
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      render(<QueryClientProvider client={queryClient}>{section.section()}</QueryClientProvider>);
      const region = within(await screen.findByRole("region", { name: section.heading }));
      await user.click(await region.findByRole("button", { name: "Revoke" }));
      const refusal = `Couldn't revoke ${section.name} — ${section.refusal}`;
      expect(await region.findByText(refusal)).toBeDefined();

      stubs.clearList();
      await act(() => queryClient.invalidateQueries());
      expect(await region.findByText(section.empty)).toBeDefined();
      expect(region.queryByText(refusal)).not.toBeInTheDocument();
    } finally {
      cleanup();
      queryClient.clear();
      confirm.mockRestore();
      stubs.restore();
    }
  });

  test(`${section.heading}: a refused revoke's line goes with the list once Dispatch refuses it`, async () => {
    const user = userEvent.setup();
    const stubs = section.stub(async () => {
      throw new ApiError(403, { code: "NOT_APPROVER", error: section.refusal });
    });
    const confirm = spyOn(window, "confirm").mockReturnValue(true);
    const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      render(<QueryClientProvider client={queryClient}>{section.section()}</QueryClientProvider>);
      const region = within(await screen.findByRole("region", { name: section.heading }));
      await user.click(await region.findByRole("button", { name: "Revoke" }));
      const named = `Couldn't revoke ${section.name} — ${section.refusal}`;
      expect(await region.findByText(named)).toBeInTheDocument();

      stubs.readList(Promise.reject(notYours()));
      await act(() => queryClient.invalidateQueries());
      expect(await region.findByText(/^Couldn't load /)).toBeInTheDocument();
      expect(region.queryByText(named)).not.toBeInTheDocument();
    } finally {
      cleanup();
      queryClient.clear();
      confirm.mockRestore();
      stubs.restore();
    }
  });

  test(`${section.heading}: a list that loaded stays, under its line, when a later read gets no answer`, async () => {
    const stubs = section.stub(async () => undefined);
    const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      render(<QueryClientProvider client={queryClient}>{section.section()}</QueryClientProvider>);
      const revoke = await screen.findByRole("button", { name: "Revoke" });
      act(() => revoke.focus());

      stubs.readList(Promise.reject(noAnswer()));
      await act(() => queryClient.invalidateQueries());
      await screen.findByText(/^Could not refresh the .+\. Showing what was last loaded\.$/);
      expect(document.activeElement).toBe(revoke);
      expect(revoke).not.toHaveAttribute("aria-disabled");
      expect(screen.queryByText(/^Couldn't load /)).not.toBeInTheDocument();
    } finally {
      cleanup();
      queryClient.clear();
      stubs.restore();
    }
  });

  test(`${section.heading}: a list that never loaded shows its error alone while Retry reads it again`, async () => {
    const user = userEvent.setup();
    const stubs = section.stub(async () => undefined);
    stubs.readList(Promise.reject(noAnswer()));
    const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      render(
        <QueryClientProvider client={queryClient}>
          <main>{section.section()}</main>
        </QueryClientProvider>
      );
      const retry = await screen.findByRole("button", { name: "Retry" });
      const answerList = stubs.holdList();
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      await afterFrameAndTasks();
      expect(retry).toHaveTextContent("Retrying…");
      expect(screen.getByText(/^Couldn't load /)).toBeInTheDocument();
      expect(screen.queryByText(/^Loading /)).not.toBeInTheDocument();

      await act(async () => answerList());
      expect(await screen.findByText(section.empty)).toBeInTheDocument();
    } finally {
      cleanup();
      queryClient.clear();
      stubs.restore();
    }
  });

  test(`${section.heading}: a revoke refreshes the list, so the revoked row leaves it`, async () => {
    const user = userEvent.setup();
    const stubs = section.stub(async () => stubs.clearList());
    const confirm = spyOn(window, "confirm").mockReturnValue(true);
    try {
      await user.click(await renderSection(section));
      const region = within(screen.getByRole("region", { name: section.heading }));
      expect(await region.findByText(section.empty)).toBeDefined();
      expect(region.queryByRole("button", { name: "Revoke" })).not.toBeInTheDocument();
      expect(stubs.revokeCalls()).toEqual([[section.rowId, keyedAttempt]]);
    } finally {
      cleanup();
      confirm.mockRestore();
      stubs.restore();
    }
  });

  test.each(lateEndings)(
    `${section.heading}: a revoke %s says it may have been made, not that it failed`,
    async (_ending, { end, stopped }) => {
      jest.useFakeTimers();
      const user = userOnFakeClock();
      let answer = (..._sent: unknown[]): Promise<never> =>
        Promise.reject(new NetworkError("/api/v1/revoke", new TypeError("Failed to fetch")));
      const stubs = section.stub((...sent: unknown[]) => answer(...sent));
      const confirm = spyOn(window, "confirm").mockReturnValue(true);
      const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      try {
        await act(async () => {
          render(
            <QueryClientProvider client={queryClient}>{section.section()}</QueryClientProvider>
          );
        });
        const region = within(await screen.findByRole("region", { name: section.heading }));
        await user.click(await region.findByRole("button", { name: "Revoke" }));
        expect(writesOf(queryClient).rows()).toMatchObject([{ keyed: true, status: "sending" }]);
        await end(queryClient, {
          mockImplementation: (next) => {
            answer = next;
          },
        });
        expect(
          region.getByText(
            stoppedWriteNote(`the revoke of ${section.name}`, "made", {
              anew: "Pressing Revoke again sends a new revoke.",
              stopped,
            })
          )
        ).toBeDefined();
      } finally {
        realClock();
        cleanup();
        queryClient.clear();
        confirm.mockRestore();
        stubs.restore();
      }
    }
  );

  test(`${section.heading}: the table's box takes tabindex -1 while a row draws Revoke, and none while the list is empty`, async () => {
    const stubs = section.stub(() => Promise.resolve());
    try {
      const revoke = await renderSection(section);
      expect(revoke.closest(TABLE_SHELL)?.getAttribute("tabindex")).toBe("-1");
      cleanup();
      stubs.clearList();
      const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      render(<QueryClientProvider client={queryClient}>{section.section()}</QueryClientProvider>);
      const empty = await screen.findByText(section.empty);
      expect(empty.closest(TABLE_SHELL)?.hasAttribute("tabindex")).toBe(false);
    } finally {
      cleanup();
      stubs.restore();
    }
  });
}

for (const [when, answer, says] of [
  ["first", null, "Couldn't load grants."],
  ["later", null, "Could not refresh the grants. Showing what was last loaded."],
  ["first", {}, "Couldn't load grants."],
  [
    "later",
    { items: "none", total: 1 },
    "Could not refresh the grants. Showing what was last loaded.",
  ],
] as const) {
  test(`Live grants: a ${when} answer that is broken counts as no answer: ${JSON.stringify(answer)}`, async () => {
    const grants = sections.find(({ heading }) => heading === "Live grants");
    if (grants === undefined) throw new Error("no section of the live grants");
    const stubs = grants.stub(async () => undefined);
    const broken = () =>
      stubs.readList(
        everyRow<{ grant_id: string }>(
          async () => answer as never,
          (grant) => grant.grant_id,
          "The list kept changing."
        ) as Promise<never>
      );
    if (when === "first") broken();
    const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      render(<QueryClientProvider client={queryClient}>{grants.section()}</QueryClientProvider>);
      if (when === "later") {
        await screen.findByRole("button", { name: "Revoke" });
        broken();
        await act(() => queryClient.invalidateQueries());
      }
      await screen.findByText(says);
      expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();
      expect(screen.queryAllByRole("button", { name: "Revoke" })).toHaveLength(
        when === "later" ? 1 : 0
      );
    } finally {
      cleanup();
      queryClient.clear();
      stubs.restore();
    }
  });
}

test("Live grants: a list of grants nobody may revoke leaves the table's box with no tabindex", async () => {
  const list = spyOn(api, "getCredentialGrants").mockResolvedValue([
    {
      approver: null,
      created_at: "2026-10-03T12:05:00Z",
      decided_by: null,
      enrollment: { kind: "session", operator: "", runtime_id: "box-2", slot: null },
      expires_at: "2026-10-03T13:05:00Z",
      grant_id: "grant-2",
      granted: "automatic",
      names: ["WORKER_TOKEN"],
      record_id: null,
    },
  ]);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={queryClient}>
        <GrantsSection />
      </QueryClientProvider>
    );
    const line = await screen.findByText("Ends with its machine login");
    expect(screen.queryByRole("button", { name: "Revoke" })).toBeNull();
    expect(line.closest(TABLE_SHELL)?.hasAttribute("tabindex")).toBe(false);
  } finally {
    cleanup();
    queryClient.clear();
    list.mockRestore();
  }
});
