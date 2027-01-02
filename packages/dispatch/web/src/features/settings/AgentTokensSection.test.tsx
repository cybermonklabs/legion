import {
  afterEach,
  beforeAll,
  beforeEach,
  expect,
  jest,
  type Mock,
  setSystemTime,
  spyOn,
  test,
} from "bun:test";
import {
  type CredentialCapabilities,
  type DispatchTokenScope,
  NO_ROUTE_ROLLING_RELEASE_MESSAGE,
} from "@legion/contracts";
import type { AgentToken, CreatedAgentToken } from "@legion/contracts/dispatch-api-v2";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the submit site below is a form submitted with no control pressed, which user-event has no form for
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { disarm } from "../../__tests__/armed-press";
import { stubFailedCopy } from "../../__tests__/clipboard";
import { holdNotifications } from "../../__tests__/commits";
import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, frameAndTasks } from "../../__tests__/frames";
import { expectWords, focusedName, pressHeld } from "../../__tests__/held-press";
import { expectKept, expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { ReplacingError } from "../../__tests__/replacing-error";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { TABLE_SHELL } from "../../__tests__/table-shell";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { meQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { endPressOnLeaving } from "../../components/focus-place";
import { KeymapProvider } from "../../components/KeymapProvider";
import * as loader from "../../components/panel-parts-loader";
import { loadPanelParts, resetPanelParts } from "../../components/panel-parts-store";
import { SCROLLER_LABELS } from "../../components/scroller-labels";
import { inlineWarningText } from "../../theme/classes";
import { textMutedOnSurface } from "../../theme/shell-classes";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { overflowing } from "../issue-page/words-scroll-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { leftOpenBy, SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { NewTokenDialog } from "./AgentTokenDialogs";
import { TokenList } from "./AgentTokenList";
import { AgentTokensSection } from "./AgentTokensSection";
import { MINT_SCOPES } from "./agent-token-scopes";

type WritingTokenScope = Exclude<DispatchTokenScope, "read">;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let capabilities: Mock<typeof api.getCredentialCapabilities>;

const widths = { column: 1072, line: 0, need: 986 };

let lastCopy: Element | undefined;

const drawnRect = Element.prototype.getBoundingClientRect;

let listRect: Mock<Element["getBoundingClientRect"]>;

beforeEach(() => {
  capabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
  widths.column = 1072;
  widths.line = 0;
  widths.need = 986;
  lastCopy = undefined;
  listRect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.hasAttribute("data-token-list")) return new DOMRect(0, 0, widths.column, 0);
    if (this.hasAttribute("data-token-table-need")) {
      lastCopy = (this.parentElement ?? this).cloneNode(true) as Element;
      return new DOMRect(0, 0, widths.need, 0);
    }
    if (this.matches("li > p")) return new DOMRect(0, 0, widths.line, 0);
    return drawnRect.call(this);
  });
});
afterEach(() => {
  capabilities.mockRestore();
  listRect.mockRestore();
  setSystemTime();
});

const DAY_MS = 24 * 60 * 60 * 1000;

const token: AgentToken = {
  created_at: "2026-09-12T00:00:00Z",
  expires_at: new Date(Date.now() + 90 * DAY_MS).toISOString(),
  id: "11111111-1111-1111-1111-111111111111",
  last_used_at: null,
  name: "architect",
  prefix: "AbCdEf12",
  projects: [],
  revoked_at: null,
  revoked_by: null,
  scopes: ["person", "approve"],
};

function renderSection(listed: AgentToken[] = []): () => void {
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue(listed);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      <KeymapProvider>
        <AgentTokensSection />
      </KeymapProvider>
    </QueryClientProvider>
  );
  return () => {
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
  };
}

function installFonts(): { arrive: (need: number) => void; restore: () => void } {
  const fonts = new EventTarget();
  const own = Object.getOwnPropertyDescriptor(document, "fonts");
  Object.defineProperty(document, "fonts", { configurable: true, value: fonts });
  return {
    arrive: (need) => {
      widths.need = need;
      act(() => {
        fonts.dispatchEvent(new Event("loadingdone"));
      });
    },
    restore: () => {
      if (own === undefined) Reflect.deleteProperty(document, "fonts");
      else Object.defineProperty(document, "fonts", own);
    },
  };
}

async function openNewToken(user: UserEvent): Promise<HTMLElement> {
  await user.click(screen.getByRole("button", { name: "New token" }));
  return screen.findByRole("dialog", { name: "New token" });
}

async function openEdit(user: UserEvent, name: string): Promise<HTMLElement> {
  await user.click(await screen.findByRole("button", { name: `Edit ${name}` }));
  return screen.findByRole("dialog", { name: `Edit ${name}` });
}

async function writeLabel(user: UserEvent, label: string): Promise<void> {
  await user.click(screen.getByLabelText("Label"));
  await user.paste(label);
}

function scopeLabels(name: string, { hidden = false } = {}): (string | null)[] {
  return within(screen.getByRole("list", { hidden, name: `Scopes of ${name}` }))
    .getAllByRole("listitem", { hidden })
    .map((item) => item.textContent);
}

test("a revoke sent again after a lost answer and refused by a 404 draws its token as it was", async () => {
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([token]);
  const answers = [
    new NetworkError("/api/v2/tokens/token-1", new TypeError("Failed to fetch")),
    new ApiError(404, { code: "TOKEN_NOT_FOUND", error: "no such token" }),
  ];
  const revoke = spyOn(api, "revokeAgentToken").mockImplementation(async (id, bounds) => {
    bounds.sent?.({ method: "DELETE", path: `/api/v2/tokens/${id}` });
    throw answers.shift();
  });
  const confirm = spyOn(window, "confirm").mockReturnValue(true);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={queryClient}>
        <AgentTokensSection />
        <PendingWritesIndicator />
      </QueryClientProvider>
    );
    await userEvent.setup().click(await screen.findByRole("button", { name: "Revoke architect" }));
    await waitFor(() => expect(revoke).toHaveBeenCalledTimes(2), { timeout: 5_000 });
    expect(
      await screen.findByText(`Not saved: Agent token ${token.id} revoked — no such token`)
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Revoke architect" })).toBeInTheDocument();
  } finally {
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
    revoke.mockRestore();
    confirm.mockRestore();
  }
});

test("a revoke whose answer was lost and whose repeat is answered KEY_COMMITTED ends its token and reads the list again", async () => {
  const ended = { ...token, revoked_at: "2026-12-30T00:00:00Z" };
  const madeSince = { ...token, id: "33333333-3333-3333-3333-333333333333", name: "builder" };
  const listAgentTokens = spyOn(api, "listAgentTokens")
    .mockResolvedValueOnce([token])
    .mockResolvedValue([madeSince, ended]);
  const answers = [
    new NetworkError("/api/v2/tokens/token-1", new TypeError("Failed to fetch")),
    new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }),
  ];
  const revoke = spyOn(api, "revokeAgentToken").mockImplementation(async (id, bounds) => {
    bounds.sent?.({ method: "DELETE", path: `/api/v2/tokens/${id}` });
    throw answers.shift();
  });
  const confirm = spyOn(window, "confirm").mockReturnValue(true);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={queryClient}>
        <AgentTokensSection />
        <PendingWritesIndicator />
      </QueryClientProvider>
    );
    await userEvent.setup().click(await screen.findByRole("button", { name: "Revoke architect" }));
    await waitFor(() => expect(revoke).toHaveBeenCalledTimes(2), { timeout: 3_000 });
    expect(await screen.findByRole("button", { name: "Revoke builder" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Ended tokens (1)" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Revoke architect" })).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.queryByText(/^Not (saved|confirmed)/)).not.toBeInTheDocument();
    expect(new Set(revoke.mock.calls.map(([, bounds]) => bounds.key)).size).toBe(1);
  } finally {
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
    revoke.mockRestore();
    confirm.mockRestore();
  }
});

test("Settings exposes a new personal token once, copies it, and revokes an existing token", async () => {
  const user = userEvent.setup();
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([token]);
  const createAgentToken = spyOn(api, "createAgentToken").mockResolvedValue({
    ...token,
    id: "22222222-2222-2222-2222-222222222222",
    name: "reviewer",
    token: "dsp_abcdefghijklmnopqrstuvwxyz0123456789-ABCDEFG",
  });
  const revokeAgentToken = spyOn(api, "revokeAgentToken").mockResolvedValue();
  const originalConfirm = window.confirm;
  const originalClipboard = navigator.clipboard;
  const writeText = spyOn({ writeText: async () => undefined }, "writeText");
  window.confirm = () => true;
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  try {
    render(
      <QueryClientProvider client={queryClient}>
        <AgentTokensSection />
      </QueryClientProvider>
    );

    expect(await screen.findByRole("cell", { name: "dsp_AbCdEf12" })).toBeDefined();
    expect(screen.getByRole("cell", { name: "Never" })).toBeDefined();

    await openNewToken(user);
    await writeLabel(user, "reviewer");
    await user.click(screen.getByRole("button", { name: "Create token" }));

    const plaintext = "dsp_abcdefghijklmnopqrstuvwxyz0123456789-ABCDEFG";
    const origin = window.location.origin;
    const config = JSON.stringify(
      { dispatch: { enabled: true, serverUrl: origin, token: plaintext } },
      null,
      2
    );
    expect(await screen.findByText(plaintext)).toBeDefined();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    const snippets = Array.from(document.querySelectorAll("pre code"));
    const configSnippet = snippets.find((snippet) => snippet.textContent?.includes('"dispatch"'));
    expect(configSnippet?.textContent).toBe(config);
    const paragraphs = Array.from(document.querySelectorAll("p"), (p) => p.textContent);
    expect(paragraphs).toContain("Put this in ~/.config/legion/envoy.json:");
    expect(paragraphs).toContain(
      "If the file exists, replace its dispatch section with this one and keep the rest. A session under a named omp profile, or with CLAUDE_CONFIG_DIR set, reads the envoy.json in that directory instead; any other session reads the file ENVOY_CONFIG_FILE names when it is set."
    );
    const envSnippet = snippets.find((snippet) => snippet.textContent?.includes("DISPATCH_URL="));
    expect(envSnippet?.textContent).toBe(`DISPATCH_URL=${origin}\nDISPATCH_TOKEN=${plaintext}`);

    await user.click(screen.getByRole("button", { name: "Copy token" }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(plaintext));

    listAgentTokens.mockResolvedValue([
      { ...token, id: "22222222-2222-2222-2222-222222222222", name: "reviewer" },
      { ...token, revoked_at: "2026-09-13T00:00:00Z", revoked_by: "alice" },
    ]);
    await user.click(screen.getByRole("button", { name: "Revoke architect" }));
    await waitFor(() => expect(revokeAgentToken).toHaveBeenCalledWith(token.id, keyedAttempt));
    const ended = await screen.findByRole("button", { name: "Ended tokens (1)" });
    expect(ended.getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByText("Revoked")).toBeNull();
    await user.click(ended);
    expect(screen.getByText("Revoked")).toBeDefined();
    expect(screen.queryByRole("button", { name: "Revoke architect" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Edit architect" })).not.toBeInTheDocument();
  } finally {
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
    createAgentToken.mockRestore();
    revokeAgentToken.mockRestore();
    window.confirm = originalConfirm;
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
  }
});

test("Settings tells a session or tool to use a Dispatch sign-in only where the deployment serves one", async () => {
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([]);

  try {
    for (const [name, answer, shown] of [
      ["served", { dispatch_sign_in: true, machine_code_page: true }, true],
      ["no sign-in", { dispatch_sign_in: false, machine_code_page: true }, false],
      ["no machine page", { dispatch_sign_in: true, machine_code_page: false }, false],
      ["an older Dispatch", { machine_code_page: true }, false],
    ] as const) {
      capabilities.mockClear();
      capabilities.mockResolvedValue(answer as CredentialCapabilities);
      const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      render(
        <QueryClientProvider client={queryClient}>
          <AgentTokensSection />
        </QueryClientProvider>
      );
      await waitFor(() => expect(capabilities).toHaveBeenCalled());
      await waitFor(() =>
        expect(queryClient.getQueryState(["credential-capabilities"])?.status).toBe("success")
      );
      if (shown) {
        expect(
          await screen.findByRole("heading", { name: "Sign in a session or tool" }),
          name
        ).toBeDefined();
        expect(
          screen.getByText(
            "AGENT_SECRETS_URL=<broker> dispatch login --device --person <you> --scope person"
          ),
          name
        ).toBeDefined();
        expect(screen.getByText("AGENT_SECRETS_MACHINE_IDENTITY=device-login"), name).toBeDefined();
        const machineLogin = screen.getByRole("link", { name: "Machine login" });
        expect(machineLogin, name).toHaveAttribute("href", "/credentials/machine");
        expect(machineLogin.classList.contains("dispatch-inline-link"), name).toBe(true);
      } else {
        expect(
          screen.queryByRole("heading", { name: "Sign in a session or tool" }),
          name
        ).toBeNull();
        expect(screen.queryByText(/dispatch login --device/), name).toBeNull();
      }
      cleanup();
      queryClient.clear();
    }
  } finally {
    cleanup();
    listAgentTokens.mockRestore();
  }
});

test("Settings copies a new token through the legacy clipboard fallback", async () => {
  const user = userEvent.setup();
  const plaintext = "dsp_abcdefghijklmnopqrstuvwxyz0123456789-ABCDEFG";
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([]);
  const createAgentToken = spyOn(api, "createAgentToken").mockResolvedValue({
    ...token,
    id: "22222222-2222-2222-2222-222222222222",
    name: "reviewer",
    token: plaintext,
  });
  const originalClipboard = navigator.clipboard;
  const originalExecCommand = document.execCommand;
  const execCommand = spyOn({ execCommand: (_command: string) => true }, "execCommand");
  Object.defineProperty(document, "execCommand", { configurable: true, value: execCommand });
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  try {
    render(
      <QueryClientProvider client={queryClient}>
        <AgentTokensSection />
      </QueryClientProvider>
    );
    await openNewToken(user);
    await writeLabel(user, "reviewer");
    await user.click(screen.getByRole("button", { name: "Create token" }));
    await screen.findByText(plaintext);

    await user.click(screen.getByRole("button", { name: "Copy token" }));
    expect(await screen.findByText("Copied", { exact: true })).toBeDefined();
  } finally {
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
    createAgentToken.mockRestore();
    Object.defineProperty(document, "execCommand", {
      configurable: true,
      value: originalExecCommand,
    });
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
  }
});

test("Settings reports copy failure rather than Copied when copying a new token fails", async () => {
  const user = userEvent.setup();
  const plaintext = "dsp_abcdefghijklmnopqrstuvwxyz0123456789-ABCDEFG";
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([]);
  const createAgentToken = spyOn(api, "createAgentToken").mockResolvedValue({
    ...token,
    id: "22222222-2222-2222-2222-222222222222",
    name: "reviewer",
    token: plaintext,
  });
  const restoreCopy = stubFailedCopy();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  try {
    render(
      <QueryClientProvider client={queryClient}>
        <AgentTokensSection />
      </QueryClientProvider>
    );
    await openNewToken(user);
    await writeLabel(user, "reviewer");
    await user.click(screen.getByRole("button", { name: "Create token" }));
    await screen.findByText(plaintext);

    await user.click(screen.getByRole("button", { name: "Copy token" }));
    expect(await screen.findByText("Copy failed - select the text", { exact: true })).toBeDefined();
    expect(screen.queryByText("Copied", { exact: true })).toBeNull();
  } finally {
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
    createAgentToken.mockRestore();
    restoreCopy();
  }
});

const LISTS = [
  ["table", 986],
  ["list", 1100],
] as const;

function before(first: Node, second: Node): boolean {
  return (first.compareDocumentPosition(second) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
}

async function shownPanel(value: string): Promise<HTMLElement> {
  const panel = (await screen.findByText(value)).closest<HTMLElement>('[role="status"]');
  if (panel === null) throw new Error(`${value} stands in no status panel`);
  return panel;
}

test("a new token's value stands under New token and above the token list, as a table and as cards", async () => {
  const user = userEvent.setup();
  const mints = answerMints();
  try {
    for (const [list, need] of LISTS) {
      widths.need = need;
      const restore = renderSection([token]);
      try {
        await screen.findByRole(list, { name: "Agent tokens" });
        await pressNewToken(user, "reviewer");
        const panel = await shownPanel(MINTED);
        const newToken = screen.getByRole("button", { name: "New token" });
        const tokens = screen.getByRole(list, { name: "Agent tokens" });
        expect(before(newToken, panel), `${list}: New token, then the value`).toBe(true);
        expect(before(panel, tokens), `${list}: the value, then the tokens`).toBe(true);
      } finally {
        restore();
      }
    }
  } finally {
    mints.mockRestore();
  }
});

test("a new token's value takes the focus once the New token dialog closes, as a table and as cards", async () => {
  const user = userEvent.setup();
  const mints = answerMints();
  try {
    for (const [list, need] of LISTS) {
      widths.need = need;
      const restore = renderSection([token]);
      try {
        await screen.findByRole(list, { name: "Agent tokens" });
        await pressNewToken(user, "reviewer");
        const panel = await shownPanel(MINTED);
        expect(screen.queryByRole("dialog"), list).not.toBeInTheDocument();
        const first = within(panel).getByText("Copy this token now. It will not be shown again.");
        expect(first, list).toHaveFocus();
      } finally {
        restore();
      }
    }
  } finally {
    mints.mockRestore();
  }
});

function drawnList(): "table" | "cards" | null {
  const named = { hidden: true, name: "Agent tokens" };
  if (screen.queryByRole("table", named) !== null) return "table";
  return screen.queryByRole("list", named) === null ? null : "cards";
}

test("at one column the list whose table fits draws the table, and the list whose table is wider draws the cards", async () => {
  for (const [list, need] of [
    ["table", 1072],
    ["cards", 1073],
  ] as const) {
    widths.need = need;
    const restore = renderSection([token, tokenNamed(`needs ${need} px`)]);
    try {
      await screen.findByRole("button", { name: `Edit needs ${need} px` });
      expect(drawnList(), `a table that needs ${need} px in a 1,072 px column`).toBe(list);
    } finally {
      restore();
    }
  }
});

test("a new token whose table the column cannot hold turns the list to cards, and a column wide enough turns it back", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const mints = answerMints();
  const restore = renderSection([token]);
  try {
    await screen.findByRole("table", { name: "Agent tokens" });
    widths.need = 1100;
    await pressNewToken(user, "reviewer");
    await shownPanel(MINTED);
    expect(drawnList(), "the new list's table needs 1,100 px").toBe("cards");
    const box = document.querySelector("[data-token-list]");
    if (box === null) throw new Error("the list's box is not drawn");
    sizes.resize(box);
    expect(drawnList(), "the box resized to the width it had").toBe("cards");
    widths.column = 1100;
    sizes.resize(box);
    expect(drawnList(), "the column widened to 1,100 px").toBe("table");
    widths.column = 1099;
    sizes.resize(box);
    expect(drawnList(), "the column narrowed to 1,099 px").toBe("cards");
  } finally {
    restore();
    mints.mockRestore();
    sizes.restore();
  }
});

test("a font that arrives after the list is drawn has the table's need read again, and the list turns to the form that fits", async () => {
  const fonts = installFonts();
  const restore = renderSection([token]);
  try {
    await screen.findByRole("table", { name: "Agent tokens" });
    fonts.arrive(1073);
    expect(drawnList(), "the table needs 1,073 px in the font that arrived").toBe("cards");
    fonts.arrive(1072);
    expect(drawnList(), "the table needs 1,072 px in the next font").toBe("table");
    expect(document.querySelector("[data-token-table-need]")).toBeNull();
  } finally {
    restore();
    fonts.restore();
  }
});

const FORM_NEEDS = { cards: 1073, table: 1072 } as const;

for (const [from, control, to] of [
  ["table", "Edit architect", "cards"],
  ["cards", "Edit architect", "table"],
  ["cards", "architect", "table"],
] as const) {
  test(`Escape in the dialog that "${control}" opened from the ${from}, once the list behind it is the ${to}, puts the focus on that token's Edit`, async () => {
    const user = userEvent.setup();
    const fonts = installFonts();
    widths.need = FORM_NEEDS[from];
    const restore = renderSection([tokenNamed("first"), token, tokenNamed("last")]);
    try {
      await user.click(await screen.findByRole("button", { name: control }));
      await screen.findByRole("dialog", { name: "Edit architect" });
      expect(drawnList()).toBe(from);
      fonts.arrive(FORM_NEEDS[to]);
      expect(drawnList()).toBe(to);
      await user.keyboard("{Escape}");
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      expect(document.activeElement).toBe(screen.getByRole("button", { name: "Edit architect" }));
    } finally {
      restore();
      fonts.restore();
    }
  });
}

test("Escape in a token's dialog puts the focus back on its name where the card that opened it still stands", async () => {
  const user = userEvent.setup();
  widths.need = FORM_NEEDS.cards;
  const restore = renderSection([tokenNamed("first"), token]);
  try {
    const name = await screen.findByRole("button", { name: "architect" });
    await user.click(name);
    await screen.findByRole("dialog", { name: "Edit architect" });
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(document.activeElement).toBe(name);
  } finally {
    restore();
  }
});

for (const list of ["table", "cards"] as const) {
  for (const [state, read, closes] of [
    ["ended", [{ ...token, revoked_at: "2026-12-01T00:00:00Z" }], "on Escape"],
    ["gone from the list", [], "by itself"],
  ] as const) {
    test(`a token's dialog that closes ${closes} once the token is ${state} behind it leaves the focus on New token, as ${list}`, async () => {
      const user = userEvent.setup();
      widths.need = FORM_NEEDS[list];
      const others = [tokenNamed("first"), tokenNamed("last")];
      const restore = renderSection([...others, token]);
      try {
        await openEdit(user, "architect");
        spyOn(api, "listAgentTokens").mockResolvedValue([...others, ...read]);
        act(() => {
          window.dispatchEvent(new Event("visibilitychange"));
        });
        await waitFor(() =>
          expect(screen.queryByRole("button", { hidden: true, name: "Edit architect" })).toBeNull()
        );
        if (closes === "on Escape") await user.keyboard("{Escape}");
        await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
        expect(document.activeElement).toBe(screen.getByRole("button", { name: "New token" }));
      } finally {
        restore();
      }
    });
  }
}

test("the table's need is read off a copy that holds every token's row, each name cut to 40 characters, and nothing a reader reaches", async () => {
  const long = "n".repeat(40).concat(" and the rest of a long name");
  const restore = renderSection([
    tokenNamed(long),
    tokenNamed("short"),
    tokenNamed("revoked", { revoked_at: "2026-09-20T00:00:00Z" }),
  ]);
  try {
    await screen.findByRole("button", { name: "Edit short" });
    if (lastCopy === undefined) throw new Error("the list read no copy of its table");
    expect(lastCopy.getAttribute("aria-hidden")).toBe("true");
    expect(lastCopy.hasAttribute("inert")).toBe(true);
    expect(lastCopy.querySelector("[id]")).toBeNull();
    const rows = Array.from(lastCopy.querySelectorAll("tbody tr"), (row) => [
      row.firstElementChild?.textContent,
      row.lastElementChild?.textContent,
    ]);
    expect(rows).toEqual([
      ["n".repeat(40), "EditRevoke"],
      ["short", "EditRevoke"],
      ["revoked", `Revoked ${dayMonthYear.format(new Date("2026-09-20T00:00:00Z"))}`],
    ]);
    expect(document.querySelector("[data-token-table-need]")).toBeNull();
  } finally {
    restore();
  }
});

test("the first list drawn is already the one that fits the column", async () => {
  for (const [list, need] of [
    ["table", 986],
    ["cards", 1100],
  ] as const) {
    widths.need = need;
    const drawn = new Map<Element, string>();
    const watch = new MutationObserver((changes) => {
      for (const change of changes) {
        for (const node of change.addedNodes) {
          if (!(node instanceof Element)) continue;
          for (const [kind, selector] of [
            ["table", 'table[aria-label="Agent tokens"]'],
            ["cards", 'ul[aria-label="Agent tokens"]'],
          ] as const) {
            for (const each of [node, ...node.querySelectorAll(selector)]) {
              if (each.matches(selector) && each.closest('[aria-hidden="true"]') === null) {
                drawn.set(each, kind);
              }
            }
          }
        }
      }
    });
    watch.observe(document.body, { childList: true, subtree: true });
    const restore = renderSection([token]);
    try {
      await screen.findByRole("button", { name: "Edit architect" });
      watch.disconnect();
      expect([...drawn.values()], `the lists drawn, where the table needs ${need} px`).toEqual([
        list,
      ]);
    } finally {
      watch.disconnect();
      restore();
    }
  }
});

test("each card writes the days left in full where its own line holds them, else in the narrow words, and chooses again when its line changes at the same width", () => {
  const now = new Date(2026, 11, 2, 12).getTime();
  setSystemTime(now);
  widths.need = 1100;
  const wordWidth = spyOn(Range.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Range
  ) {
    return new DOMRect(0, 0, this.toString().length, 0);
  });
  const expires_at = new Date(2026, 11, 8, 12).toISOString();
  const yearAgo = new Date(2025, 11, 8, 12).toISOString();
  const short = tokenNamed("short", { expires_at });
  const long = { created_at: yearAgo, last_used_at: yearAgo };
  const listed = (first: AgentToken) => (
    <TokenList
      actions={{
        edit: () => undefined,
        held: false,
        revoke: () => undefined,
        revoking: undefined,
      }}
      now={now}
      person="alice@example.com"
      tokens={[
        first,
        tokenNamed("long", { expires_at, ...long }),
        tokenNamed("tomorrow", { expires_at: new Date(2026, 11, 3, 12).toISOString() }),
      ]}
    />
  );
  const lines = () =>
    Array.from(screen.getByRole("list", { name: "Agent tokens" }).children, (card) => {
      const facts = card.lastElementChild as HTMLElement;
      return [facts.textContent, facts.classList.contains("tracking-tighter")];
    });
  const full = "Created 3mo ago · Used never · Expires in 6 days";
  const narrow = "Created 12mo ago · Used 12mo ago · Expires in 6d";
  const tomorrow = "Created 3mo ago · Used never · Expires tomorrow";
  try {
    widths.line = full.length;
    const { rerender, unmount } = render(listed(short));
    expect(lines(), "a line that holds the first card's full words alone").toEqual([
      [full, false],
      [narrow, false],
      [tomorrow, false],
    ]);
    for (const words of ["in 6 days", "in 6d"]) {
      expect(screen.getByText(words).closest("time")?.className, words).toBe(inlineWarningText);
    }

    rerender(listed({ ...short, ...long }));
    expect(lines()[0], "the first card, once its own line is longer").toEqual([narrow, false]);
    rerender(listed(short));
    expect(lines()[0], "the first card, once its line is short again").toEqual([full, false]);
    unmount();

    widths.line = narrow.length - 1;
    render(listed({ ...short, ...long }));
    expect(lines()[0], "a line that holds neither form at its usual spacing").toEqual([
      narrow,
      true,
    ]);
  } finally {
    cleanup();
    wordWidth.mockRestore();
  }
});

test("after Create token one Tab reaches Copy token, and Enter copies the made token's value", async () => {
  const user = userEvent.setup();
  const mints = answerMints();
  const originalClipboard = navigator.clipboard;
  const writeText = spyOn({ writeText: async (_text: string) => undefined }, "writeText");
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  try {
    for (const [list, need] of LISTS) {
      widths.need = need;
      writeText.mockClear();
      const restore = renderSection([token]);
      try {
        await screen.findByRole(list, { name: "Agent tokens" });
        await pressNewToken(user, "reviewer");
        await shownPanel(MINTED);
        await user.tab();
        expect(screen.getByRole("button", { name: "Copy token" }), list).toHaveFocus();
        await user.keyboard("{Enter}");
        await waitFor(() => expect(writeText, list).toHaveBeenCalledWith(MINTED));
      } finally {
        restore();
      }
    }
  } finally {
    mints.mockRestore();
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
  }
});

function box(label: string, subject: string): HTMLButtonElement {
  return screen.getByRole<HTMLButtonElement>("checkbox", { name: `${label} (${subject})` });
}

test("a token's Edit dialog shows the scopes it holds, and Save sends the whole set", async () => {
  const user = userEvent.setup();
  const personOnly: AgentToken = { ...token, scopes: ["person"] };
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([personOnly]);
  const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes").mockImplementation(
    async (id: string, scopes: WritingTokenScope[]) => ({ ...personOnly, id, scopes })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  try {
    render(
      <QueryClientProvider client={queryClient}>
        <AgentTokensSection />
      </QueryClientProvider>
    );

    await screen.findByRole("cell", { name: "dsp_AbCdEf12" });
    expect(scopeLabels("architect")).toEqual(["Act as you"]);
    expect(screen.queryByRole("checkbox")).toBeNull();

    await openEdit(user, "architect");
    expect(box("Act as you", "architect")).toBeChecked();
    expect(box("Approve and control credentials", "architect")).not.toBeChecked();

    await user.click(box("Approve and control credentials", "architect"));
    expect(box("Approve and control credentials", "architect")).toBeChecked();
    expect(setAgentTokenScopes).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(setAgentTokenScopes).toHaveBeenCalledWith(
        personOnly.id,
        ["person", "approve"],
        keyedAttempt
      )
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(scopeLabels("architect")).toEqual(["Act as you", "Approve"]);

    await openEdit(user, "architect");
    expect(box("Approve and control credentials", "architect")).toBeChecked();
    expect(screen.queryByRole("checkbox", { name: "Read only (architect)" })).toBeNull();
    await user.click(box("Act as you", "architect"));
    expect(box("Approve and control credentials", "architect")).not.toBeChecked();
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(setAgentTokenScopes).toHaveBeenLastCalledWith(personOnly.id, [], keyedAttempt)
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(screen.getByText("No scope")).toBeDefined();
    for (const call of setAgentTokenScopes.mock.calls) expect(call[1]).not.toContain("read");

    await openEdit(user, "architect");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await openEdit(user, "architect");
    await user.click(box("Act as you", "architect"));
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(setAgentTokenScopes).toHaveBeenCalledTimes(2);
  } finally {
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
    setAgentTokenScopes.mockRestore();
  }
});

const dayMonth = new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short" });
const dayMonthYear = new Intl.DateTimeFormat(undefined, {
  day: "numeric",
  month: "short",
  year: "numeric",
});

function expectExpiryDaysAhead(
  expiresAt: string | null | undefined,
  days: number,
  before: number,
  after: number
): void {
  const at = Date.parse(expiresAt ?? "");
  expect(at).toBeGreaterThanOrEqual(before + days * DAY_MS);
  expect(at).toBeLessThanOrEqual(after + days * DAY_MS);
}

test("the New token dialog starts with both scopes and 90 days, and sends the set the reader chose", async () => {
  const user = userEvent.setup();
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([]);
  const createAgentToken = spyOn(api, "createAgentToken").mockResolvedValue({
    ...token,
    id: "22222222-2222-2222-2222-222222222222",
    name: "reviewer",
    scopes: ["person"],
    token: "dsp_abcdefghijklmnopqrstuvwxyz0123456789-ABCDEFG",
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  try {
    render(
      <QueryClientProvider client={queryClient}>
        <AgentTokensSection />
      </QueryClientProvider>
    );

    const dialog = await openNewToken(user);
    expect(box("Act as you", "new token")).toBeChecked();
    expect(box("Approve and control credentials", "new token")).toBeChecked();
    expect(within(dialog).getByRole("radio", { name: "90 days" })).toBeChecked();

    await user.click(box("Approve and control credentials", "new token"));
    expect(box("Approve and control credentials", "new token")).not.toBeChecked();
    expect(box("Act as you", "new token")).toBeChecked();

    await writeLabel(user, "reviewer");
    const before = Date.now();
    await user.click(screen.getByRole("button", { name: "Create token" }));
    await waitFor(() =>
      expect(createAgentToken).toHaveBeenCalledWith(
        { expires_at: expect.any(String), name: "reviewer", scopes: ["person"] },
        keyedAttempt
      )
    );
    expectExpiryDaysAhead(createAgentToken.mock.calls[0]?.[0].expires_at, 90, before, Date.now());
  } finally {
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
    createAgentToken.mockRestore();
  }
});

test("New token with 30 days picked mints a token whose expires_at is 30 days ahead", async () => {
  const user = userEvent.setup();
  const createAgentToken = answerMints();
  const restore = renderSection();

  try {
    const dialog = await openNewToken(user);
    await user.click(within(dialog).getByRole("radio", { name: "30 days" }));
    const shown = dayMonthYear.format(new Date(Date.now() + 30 * DAY_MS));
    expect(within(dialog).getByText(shown).parentElement?.textContent).toBe(`Expires ${shown}`);
    await writeLabel(user, "monthly");
    const before = Date.now();
    await user.click(screen.getByRole("button", { name: "Create token" }));
    await waitFor(() => expect(createAgentToken).toHaveBeenCalledTimes(1));
    const after = Date.now();
    expect(createAgentToken.mock.calls[0]?.[0].name).toBe("monthly");
    expectExpiryDaysAhead(createAgentToken.mock.calls[0]?.[0].expires_at, 30, before, after);
  } finally {
    restore();
    createAgentToken.mockRestore();
  }
});

test("New token with 366 days picked mints a minute inside 366 days", async () => {
  const user = userEvent.setup();
  const createAgentToken = answerMints();
  const restore = renderSection();

  try {
    const dialog = await openNewToken(user);
    await user.click(within(dialog).getByRole("radio", { name: "366 days" }));
    await writeLabel(user, "yearly");
    const before = Date.now();
    await user.click(screen.getByRole("button", { name: "Create token" }));
    await waitFor(() => expect(createAgentToken).toHaveBeenCalledTimes(1));
    const after = Date.now();
    const expiresAt = new Date(createAgentToken.mock.calls[0]?.[0].expires_at ?? "").getTime();
    expect(expiresAt).toBeGreaterThanOrEqual(before + 366 * DAY_MS - 60 * 1000);
    expect(expiresAt).toBeLessThanOrEqual(after + 366 * DAY_MS - 60 * 1000);
  } finally {
    restore();
    createAgentToken.mockRestore();
  }
});

function dateValue(at: Date): string {
  return `${at.getFullYear()}-${String(at.getMonth() + 1).padStart(2, "0")}-${String(at.getDate()).padStart(2, "0")}`;
}

test("New token with a date mints to that date, and refuses one in the past or past 366 days ahead", async () => {
  const user = userEvent.setup();
  const createAgentToken = answerMints();
  const restore = renderSection();

  try {
    const dialog = await openNewToken(user);
    await writeLabel(user, "dated");
    await user.click(within(dialog).getByRole("radio", { name: "A date…" }));
    const date = within(dialog).getByLabelText<HTMLInputElement>("Expiry date");
    const submitted = date.closest("form") as HTMLFormElement;
    await user.clear(date);
    // The form submitted with no control pressed: user-event has no form for submit.
    fireEvent.submit(submitted);
    await settle();
    expect(createAgentToken, "a mint with no date").not.toHaveBeenCalled();
    for (const refused of [dateValue(new Date(Date.now() - DAY_MS)), dateValue(new Date())]) {
      await user.clear(date);
      await user.type(date, refused);
      // The form submitted with no control pressed: user-event has no form for submit.
      fireEvent.submit(submitted);
      await settle();
      expect(createAgentToken, `a mint to "${refused}"`).not.toHaveBeenCalled();
    }
    await user.clear(date);
    await user.type(date, dateValue(new Date(Date.now() + 367 * DAY_MS)));
    expect(date.hasAttribute("aria-invalid"), "the words before the field is left").toBe(false);
    await user.tab();
    expect(date.getAttribute("aria-invalid")).toBe("true");
    const [first, last] = [date.min, date.max].map((day) =>
      dayMonthYear.format(new Date(`${day}T12:00`))
    );
    expect(date).toHaveAccessibleDescription(`Choose a date from ${first} to ${last}.`);
    // form for submit, and a press of Create token is the browser's to refuse first.
    fireEvent.submit(submitted);
    await settle();
    expect(createAgentToken).not.toHaveBeenCalled();

    const picked = new Date(Date.now() + 10 * DAY_MS);
    await user.clear(date);
    await user.type(date, dateValue(picked));
    expect(date.hasAttribute("aria-invalid")).toBe(false);
    await user.click(screen.getByRole("button", { name: "Create token" }));
    await waitFor(() => expect(createAgentToken).toHaveBeenCalledTimes(1));
    const expiresAt = new Date(createAgentToken.mock.calls[0]?.[0].expires_at ?? "");
    expect(dateValue(expiresAt)).toBe(dateValue(picked));
  } finally {
    restore();
    createAgentToken.mockRestore();
  }
});

test("New token opens before its expiry choices have come and holds Create token until they do", async () => {
  const user = userEvent.setup();
  const createAgentToken = answerMints();
  const parts = await loader.importPanelParts();
  const come = Promise.withResolvers<loader.PanelParts>();
  const load = spyOn(loader, "importPanelParts").mockReturnValue(come.promise);
  resetPanelParts();
  const restore = renderSection();
  try {
    const dialog = await openNewToken(user);
    expect(within(dialog).queryByRole("radio")).toBeNull();
    await writeLabel(user, "early");
    const create = within(dialog).getByRole("button", { name: "Create token" });
    expect(create).toHaveAttribute("aria-disabled", "true");
    expect(create).toHaveAccessibleDescription("The expiry choices have not loaded.");
    await user.click(create);
    await user.type(within(dialog).getByLabelText("Label"), "{Enter}");
    expect(createAgentToken).not.toHaveBeenCalled();

    await act(async () => come.resolve(parts));
    expect(within(dialog).getByRole("radio", { name: "90 days" })).toBeChecked();
    expect(within(dialog).getByLabelText("Label")).toHaveFocus();
    await user.click(create);
    await waitFor(() => expect(createAgentToken).toHaveBeenCalledTimes(1));
  } finally {
    restore();
    load.mockRestore();
    createAgentToken.mockRestore();
    await loadPanelParts();
  }
});

test("expiry choices that cannot load say so in their place, and Retry asks for them again", async () => {
  const user = userEvent.setup();
  const parts = await loader.importPanelParts();
  let asked = Promise.withResolvers<loader.PanelParts>();
  const load = spyOn(loader, "importPanelParts").mockImplementation(() => asked.promise);
  resetPanelParts();
  const restore = renderSection();
  try {
    const dialog = await openNewToken(user);
    await act(async () => asked.reject(new Error("404")));
    const refusal = within(dialog).getByRole("alert");
    expect(refusal).toHaveTextContent("Could not load the expiry choices.");
    asked = Promise.withResolvers<loader.PanelParts>();
    const retry = within(refusal).getByRole("button", { name: "Retry" });
    await user.click(retry);
    expect(load).toHaveBeenCalledTimes(2);
    expect(retry).toHaveAttribute("aria-disabled", "true");
    await act(async () => asked.reject(new Error("404")));
    expect(retry).not.toHaveAttribute("aria-disabled");
    asked = Promise.withResolvers<loader.PanelParts>();
    await user.click(retry);
    await act(async () => asked.resolve(parts));
    expect(within(dialog).queryByRole("alert")).toBeNull();
    expect(within(dialog).getByRole("radio", { name: "90 days" })).toBeChecked();
    expect(dialog.contains(document.activeElement), "the focus left the dialog").toBe(true);
  } finally {
    restore();
    load.mockRestore();
    await loadPanelParts();
  }
});

test("a correct year typed digit by digit in the expiry date draws no refusal, and a wrong date is refused once sent", async () => {
  const user = userEvent.setup();
  const restore = renderSection();
  try {
    const dialog = await openNewToken(user);
    await user.click(within(dialog).getByRole("radio", { name: "A date…" }));
    const date = within(dialog).getByLabelText<HTMLInputElement>("Expiry date");
    date.focus();
    const picked = dateValue(new Date(Date.now() + 10 * DAY_MS));
    const [year, rest] = [picked.slice(0, 4), picked.slice(4)];
    for (let typed = 1; typed <= 4; typed += 1) {
      fireEvent.change(date, {
        target: { value: `${year.slice(0, typed).padStart(4, "0")}${rest}` },
      });
      expect(date.hasAttribute("aria-invalid"), `after ${typed} digits of ${year}`).toBe(false);
    }
    fireEvent.change(date, { target: { value: `0002${rest}` } });
    fireEvent.invalid(date);
    expect(date.getAttribute("aria-invalid")).toBe("true");
  } finally {
    restore();
  }
});

const LABELS: Readonly<Record<DispatchTokenScope, string>> = {
  person: "Act as you",
  approve: "Approve and control credentials",
  p0: "Set P0",
  settings: "Change settings",
  "issue-create": "Create issues",
  read: "Read only",
};

const MINT_BOXES: readonly (readonly [DispatchTokenScope, string])[] = (
  ["person", "approve", "p0", "settings", "issue-create", "read"] as const
).map((scope) => [scope, LABELS[scope]] as const);

function setP0Box(subject: string): HTMLButtonElement | null {
  return screen.queryByRole<HTMLButtonElement>("checkbox", { name: `${LABELS.p0} (${subject})` });
}

function drawnSetP0Box(subject: string): Promise<HTMLButtonElement> {
  return screen.findByRole<HTMLButtonElement>("checkbox", { name: `${LABELS.p0} (${subject})` });
}

function issueCreateBox(subject: string): HTMLButtonElement | null {
  return screen.queryByRole<HTMLButtonElement>("checkbox", {
    name: `${LABELS["issue-create"]} (${subject})`,
  });
}

function drawnIssueCreateBox(subject: string): Promise<HTMLButtonElement> {
  return screen.findByRole<HTMLButtonElement>("checkbox", {
    name: `${LABELS["issue-create"]} (${subject})`,
  });
}

function drawnMintBoxes(): (readonly [DispatchTokenScope, HTMLButtonElement])[] {
  return MINT_BOXES.flatMap(([id, label]) => {
    const drawn =
      id === "p0" || id === "settings" || id === "issue-create"
        ? screen.queryByRole<HTMLButtonElement>("checkbox", { name: `${label} (new token)` })
        : box(label, "new token");
    return drawn === null ? [] : [[id, drawn] as const];
  });
}

function formHolds(): DispatchTokenScope[] {
  return drawnMintBoxes()
    .filter(([, drawn]) => drawn.getAttribute("aria-checked") === "true")
    .map(([id]) => id);
}

const SETUP: Record<string, readonly DispatchTokenScope[]> = {
  "person,approve": [],
  "person,approve,p0": ["p0"],
  p0: ["p0", "person"],
  "person,approve,issue-create": ["issue-create"],
  "person,issue-create": ["approve", "issue-create"],
  "issue-create": ["issue-create", "person"],
  "person,approve,p0,issue-create": ["p0", "issue-create"],
  read: ["person", "read"],
  "person,read": ["approve", "read"],
};

type WhoamiAnswer = { readonly scopes: readonly string[] } | "failed";

const NAMES_ALL_OPT_IN: WhoamiAnswer = { scopes: ["person", "approve", "p0", "issue-create"] };

const NAMES_NO_ISSUE_CREATE: WhoamiAnswer = { scopes: ["person", "approve", "p0"] };

const NAMES_NO_OPT_IN: WhoamiAnswer = { scopes: ["person", "approve"] };

function answerWhoami(
  answer: WhoamiAnswer,
  { held = false }: { held?: boolean } = {}
): { asked: () => number; release: () => void } {
  let asked = 0;
  const gate = Promise.withResolvers<void>();
  if (!held) gate.resolve();
  answerRequests(
    http.get("/api/v2/me", async () => {
      asked += 1;
      await gate.promise;
      return answer === "failed"
        ? Response.json({ code: "INTERNAL", error: "the server failed" }, { status: 500 })
        : Response.json(meAnswer([...answer.scopes]));
    })
  );
  return { asked: () => asked, release: () => gate.resolve() };
}

function meAnswer(scopes: readonly string[], memberKind = "full") {
  return {
    kind: "user",
    person: "alice",
    member_kind: memberKind,
    scopes,
    cut: null,
    project: null,
    project_scope: null,
    service: null,
    session: null,
    sign_in_required: false,
  };
}

const coreProject = {
  key: "CORE",
  name: "Core",
  created_at: "2026-09-12T00:00:00Z",
  open_asks: 0,
  gated_steps: [],
  proven_sessions: false,
};

test("the New token dialog's Change settings starts unticked and cannot coexist with read only", async () => {
  const user = userEvent.setup();
  answerWhoami({ scopes: ["person", "approve", "p0", "settings"] });
  const restore = renderSection();
  try {
    await openNewToken(user);
    const settings = await screen.findByRole<HTMLButtonElement>("checkbox", {
      name: "Change settings (new token)",
    });
    expect(settings).not.toBeChecked();
    await user.click(settings);
    expect(settings).toBeChecked();
    await user.click(box("Read only", "new token"));
    expect(settings).not.toBeChecked();
    expect(box("Read only", "new token")).toBeChecked();
  } finally {
    restore();
  }
});

const STATE_TABLE: readonly {
  state: string;
  holds: readonly DispatchTokenScope[];
  press: DispatchTokenScope;
  result: readonly DispatchTokenScope[];
}[] = [
  {
    state: "at its start (person and approve on)",
    holds: ["person", "approve"],
    press: "read",
    result: ["person", "read"],
  },
  { state: "with read on alone", holds: ["read"], press: "approve", result: ["person", "approve"] },
  {
    state: "with read and person on",
    holds: ["person", "read"],
    press: "approve",
    result: ["person", "approve"],
  },
  { state: "with read on alone", holds: ["read"], press: "person", result: ["person", "read"] },
  {
    state: "with read and person on",
    holds: ["person", "read"],
    press: "person",
    result: ["read"],
  },
  {
    state: "with approve and person on",
    holds: ["person", "approve"],
    press: "person",
    result: [],
  },
  { state: "with read on alone", holds: ["read"], press: "read", result: [] },
  {
    state: "at its start (person and approve on)",
    holds: ["person", "approve"],
    press: "p0",
    result: ["person", "approve", "p0"],
  },
  {
    state: "with person, approve and p0 on",
    holds: ["person", "approve", "p0"],
    press: "read",
    result: ["person", "read"],
  },
  { state: "with read on alone", holds: ["read"], press: "p0", result: ["p0"] },
  {
    state: "with read and person on",
    holds: ["person", "read"],
    press: "p0",
    result: ["person", "p0"],
  },
  {
    state: "with person, approve and p0 on",
    holds: ["person", "approve", "p0"],
    press: "person",
    result: ["p0"],
  },
  { state: "with p0 on alone", holds: ["p0"], press: "p0", result: [] },
  {
    state: "at its start (person and approve on)",
    holds: ["person", "approve"],
    press: "issue-create",
    result: ["person", "approve", "issue-create"],
  },
  {
    state: "with read on alone",
    holds: ["read"],
    press: "issue-create",
    result: ["issue-create"],
  },
  {
    state: "with read and person on",
    holds: ["person", "read"],
    press: "issue-create",
    result: ["person", "issue-create"],
  },
  {
    state: "with issue-create on alone",
    holds: ["issue-create"],
    press: "read",
    result: ["read"],
  },
  {
    state: "with person and issue-create on",
    holds: ["person", "issue-create"],
    press: "read",
    result: ["person", "read"],
  },
  {
    state: "with person, approve, p0 and issue-create on",
    holds: ["person", "approve", "p0", "issue-create"],
    press: "read",
    result: ["person", "read"],
  },
  {
    state: "with person, approve and issue-create on",
    holds: ["person", "approve", "issue-create"],
    press: "person",
    result: ["issue-create"],
  },
  {
    state: "with person, approve, p0 and issue-create on",
    holds: ["person", "approve", "p0", "issue-create"],
    press: "person",
    result: ["p0", "issue-create"],
  },
  {
    state: "with issue-create on alone",
    holds: ["issue-create"],
    press: "issue-create",
    result: [],
  },
];

for (const row of STATE_TABLE) {
  const ticks = !row.holds.includes(row.press);
  const event = `${ticks ? "ticking" : "clearing"} ${LABELS[row.press]}`;
  const result = row.result.length === 0 ? "nothing" : row.result.join(" and ");
  test(`the New token dialog ${row.state}: ${event} leaves ${result} on`, async () => {
    const user = userEvent.setup();
    answerWhoami(NAMES_ALL_OPT_IN);
    const restore = renderSection();
    try {
      await openNewToken(user);
      await drawnSetP0Box("new token");
      await drawnIssueCreateBox("new token");
      for (const scope of SETUP[row.holds.join(",")] ?? []) {
        await user.click(box(LABELS[scope], "new token"));
      }
      expect(formHolds()).toEqual([...row.holds]);

      await user.click(box(LABELS[row.press], "new token"));
      expect(formHolds()).toEqual([...row.result]);
      for (const [, drawn] of drawnMintBoxes()) expect(drawn.disabled).toBe(false);
    } finally {
      restore();
    }
  });
}

test("the New token dialog sends read and person for a token that reads as its person", async () => {
  const user = userEvent.setup();
  const createAgentToken = spyOn(api, "createAgentToken").mockResolvedValue({
    ...token,
    id: "22222222-2222-2222-2222-222222222222",
    name: "reader",
    scopes: ["person", "read"],
    token: "dsp_abcdefghijklmnopqrstuvwxyz0123456789-ABCDEFG",
  });
  const restore = renderSection();

  try {
    await openNewToken(user);
    await user.click(box("Approve and control credentials", "new token"));
    await user.click(box("Read only", "new token"));
    expect(formHolds()).toEqual(["person", "read"]);
    await writeLabel(user, "reader");
    await user.click(screen.getByRole("button", { name: "Create token" }));
    await waitFor(() =>
      expect(createAgentToken).toHaveBeenCalledWith(
        { expires_at: expect.any(String), name: "reader", scopes: ["person", "read"] },
        keyedAttempt
      )
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await openNewToken(user);
    expect(formHolds()).toEqual(["person", "approve"]);
    expect((screen.getByLabelText("Label") as HTMLInputElement).value).toBe("");
  } finally {
    restore();
    createAgentToken.mockRestore();
  }
});

test("the New token dialog sends read alone for a token that only reads", async () => {
  const user = userEvent.setup();
  const createAgentToken = spyOn(api, "createAgentToken").mockResolvedValue({
    ...token,
    id: "44444444-4444-4444-4444-444444444444",
    name: "plain-reader",
    scopes: ["read"],
    token: "dsp_abcdefghijklmnopqrstuvwxyz0123456789-HIJKLMN",
  });
  const restore = renderSection();

  try {
    await openNewToken(user);
    for (const scope of SETUP.read ?? []) await user.click(box(LABELS[scope], "new token"));
    expect(formHolds()).toEqual(["read"]);
    await writeLabel(user, "plain-reader");
    await user.click(screen.getByRole("button", { name: "Create token" }));
    await waitFor(() =>
      expect(createAgentToken).toHaveBeenCalledWith(
        { expires_at: expect.any(String), name: "plain-reader", scopes: ["read"] },
        keyedAttempt
      )
    );
  } finally {
    restore();
    createAgentToken.mockRestore();
  }
});

test("a read-only token's Edit dialog shows its scopes and offers no box to change them", async () => {
  const user = userEvent.setup();
  const reader: AgentToken = {
    ...token,
    id: "33333333-3333-3333-3333-333333333333",
    name: "reader",
    scopes: ["read", "person"],
  };
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([reader, token]);
  const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes");
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  try {
    render(
      <QueryClientProvider client={queryClient}>
        <AgentTokensSection />
      </QueryClientProvider>
    );

    await screen.findByRole("button", { name: "Edit reader" });
    expect(scopeLabels("reader")).toEqual(["Act as you", "Read only"]);
    expect(scopeLabels("architect")).toEqual(["Act as you", "Approve"]);

    const dialog = await openEdit(user, "reader");
    const shown = within(dialog).getByRole("list", { name: "What reader may do" });
    expect(Array.from(shown.querySelectorAll("li"), (item) => item.textContent)).toEqual([
      "Act as you",
      "Read only",
    ]);
    for (const [, label] of MINT_BOXES) {
      expect(screen.queryByRole("checkbox", { name: `${label} (reader)` })).toBeNull();
    }
    expect(within(dialog).queryByRole("button", { name: "Save" })).toBeNull();
    await user.click(within(dialog).getByRole("button", { name: "Close" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();

    await openEdit(user, "architect");
    expect(box("Act as you", "architect")).toBeChecked();
    expect(box("Approve and control credentials", "architect")).toBeChecked();
    expect(screen.queryByRole("checkbox", { name: "Read only (architect)" })).toBeNull();
    expect(setAgentTokenScopes).not.toHaveBeenCalled();
  } finally {
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
    setAgentTokenScopes.mockRestore();
  }
});

test("the token table's box takes tabindex -1 while it lists a token, live or ended, and none while it lists none", async () => {
  let restore = renderSection([]);
  try {
    const empty = await screen.findByRole("table", { name: "Agent tokens" });
    expect(within(empty).getByText("No agent tokens yet.")).toBeDefined();
    expect(empty.closest(TABLE_SHELL)?.hasAttribute("tabindex")).toBe(false);
    restore();
    restore = renderSection([{ ...token, revoked_at: "2026-09-13T00:00:00Z" }]);
    const ended = await screen.findByRole("button", { name: "Ended tokens (1)" });
    expect(ended.closest(TABLE_SHELL)?.getAttribute("tabindex")).toBe("-1");
    restore();
    restore = renderSection([token]);
    const revoke = await screen.findByRole("button", { name: "Revoke architect" });
    expect(revoke.closest(TABLE_SHELL)?.getAttribute("tabindex")).toBe("-1");
  } finally {
    restore();
  }
});

function tokenNamed(name: string, fields: Partial<AgentToken> = {}): AgentToken {
  return { ...token, id: `id-${name}`, name, prefix: `${name.slice(0, 4)}0000`, ...fields };
}

function withoutExpiry(name: string): AgentToken {
  return Object.fromEntries(
    Object.entries(tokenNamed(name)).filter(([field]) => field !== "expires_at")
  ) as unknown as AgentToken;
}

test("a token listed with no expires_at draws as live with no expiry, as a table and as cards", async () => {
  setSystemTime(new Date(2026, 11, 2, 12, 0, 0));
  for (const [list, need] of LISTS) {
    widths.need = need;
    const restore = renderSection([withoutExpiry("unexpiring")]);
    try {
      await screen.findByRole(list, { name: "Agent tokens" });
      expect(screen.getByRole("button", { name: "Edit unexpiring" }), list).toBeDefined();
      const section = screen.getByRole("region", { name: "Agent tokens" });
      expect(section.innerHTML, `${list}: no warning`).not.toContain(inlineWarningText);
      expect(section.textContent, `${list}: no date`).not.toMatch(/Invalid|Expired|\b20\d\d\b/);
      if (list === "table") {
        const row = screen.getAllByRole("row").find((each) => each.textContent?.includes("unexp"));
        if (row === undefined) throw new Error("the token's row is not drawn");
        expect(row.children[5]?.textContent, "the Expires cell").toBe("");
      } else {
        const card = screen.getByRole("list", { name: "Agent tokens" }).firstElementChild;
        expect(card?.lastElementChild?.textContent).toBe("Created 3mo ago · Used never");
      }
    } finally {
      restore();
    }
  }
});

test("the Edit dialog of a token listed with no expires_at opens and names no expiry", async () => {
  const user = userEvent.setup();
  const restore = renderSection([withoutExpiry("unexpiring")]);
  try {
    const dialog = await openEdit(user, "unexpiring");
    expect(within(dialog).getByText(/^dsp_unex0000/).textContent).toBe("dsp_unex0000");
    expect(dialog.textContent).not.toMatch(/Invalid|expire/i);
    expect(box("Act as you", "unexpiring")).toBeChecked();
  } finally {
    restore();
  }
});

function rowNames(): string[] {
  return screen
    .getAllByRole("row")
    .slice(1)
    .flatMap((row) => {
      const name = row.querySelector("td div[title]");
      return name === null ? [] : [name.textContent ?? ""];
    });
}

test("live tokens stand first in the list's order, and ended ones below under a closed toggle", async () => {
  const user = userEvent.setup();
  const revokedAt = "2026-09-20T00:00:00Z";
  const expired = new Date(Date.now() - DAY_MS).toISOString();
  const restore = renderSection([
    tokenNamed("revoked-first", { revoked_at: revokedAt }),
    tokenNamed("live-second"),
    tokenNamed("expired-third", { expires_at: expired }),
    tokenNamed("live-fourth"),
  ]);

  try {
    await screen.findByRole("button", { name: "Edit live-second" });
    expect(rowNames()).toEqual(["live-second", "live-fourth"]);
    const toggle = screen.getByRole("button", { name: "Ended tokens (2)" });
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(toggle.querySelector('svg[aria-hidden="true"]'), "the toggle's triangle").not.toBeNull();
    expect(screen.queryByText("revoked-first")).toBeNull();

    await user.click(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(rowNames()).toEqual(["live-second", "live-fourth", "revoked-first", "expired-third"]);
    const rows = screen.getAllByRole("row");
    const toggleRow = toggle.closest("tr");
    const rowOf = (name: string) => rows.find((row) => within(row).queryByText(name) !== null);
    expect(rows.indexOf(toggleRow as HTMLTableRowElement)).toBe(3);
    for (const name of ["revoked-first", "expired-third"]) {
      const row = rowOf(name) as HTMLElement;
      expect(row.className, `${name}'s row`).toContain(textMutedOnSurface);
      expect(within(row).queryByRole("button", { name: `Edit ${name}` })).toBeNull();
      expect(within(row).queryByRole("button", { name: `Revoke ${name}` })).toBeNull();
    }
    expect(within(rowOf("revoked-first") as HTMLElement).getByText("Revoked")).toBeDefined();
    const expiredRow = rowOf("expired-third") as HTMLElement;
    expect(within(expiredRow).getByText("Expired")).toBeDefined();
    expect(within(expiredRow).queryByText("Revoked")).toBeNull();
    for (const name of ["live-second", "live-fourth"]) {
      expect(rowOf(name)?.className, `${name}'s row`).not.toContain(textMutedOnSurface);
    }
  } finally {
    restore();
  }
});

function expiresCell(name: string): HTMLElement {
  const row = screen.getAllByRole("row").find((each) => within(each).queryByText(name) !== null);
  const time = row?.querySelectorAll("time");
  const cell = time?.[time.length - 1];
  if (cell === undefined) throw new Error(`no Expires of ${name}`);
  return cell as HTMLElement;
}

test("within 7 days of its expiry a token shows the days left in the warning colour, and at 8 days a plain date", async () => {
  const now = new Date(2026, 11, 2, 12, 0, 0);
  setSystemTime(now);
  const at = (days: number, hours = 0) =>
    new Date(2026, 11, 2 + days, 12 + hours, 0, 0).toISOString();
  const restore = renderSection([
    tokenNamed("six-days", { expires_at: at(6) }),
    tokenNamed("eight-days", { expires_at: at(8) }),
    tokenNamed("today", { expires_at: at(0, 6) }),
    tokenNamed("seven-days", { expires_at: at(7) }),
  ]);

  try {
    await screen.findByRole("button", { name: "Edit six-days" });
    const six = expiresCell("six-days");
    const sixAt = new Date(at(6));
    expect(six.textContent).toBe(`${dayMonth.format(sixAt)} · in 6 days`);
    expect(six.className).toBe(inlineWarningText);
    expect(six.getAttribute("title")).toBe(sixAt.toLocaleString());

    const seven = expiresCell("seven-days");
    expect(seven.textContent).toBe(`${dayMonth.format(new Date(at(7)))} · in 7 days`);
    expect(seven.className).toBe(inlineWarningText);

    const today = expiresCell("today");
    expect(today.textContent).toBe(`${dayMonth.format(new Date(at(0, 6)))} · today`);
    expect(today.className).toBe(inlineWarningText);

    const eight = expiresCell("eight-days");
    const eightAt = new Date(at(8));
    expect(eight.textContent).toBe(dayMonthYear.format(eightAt));
    expect(eight.className).not.toContain(inlineWarningText);
    expect(eight.getAttribute("title")).toBe(eightAt.toLocaleString());
  } finally {
    restore();
  }
});

const REVOKED_AT = new Date(2026, 11, 1, 12);

function revokedTokens(): AgentToken[] {
  const revoked = { expires_at: "2027-11-20T12:00:00Z", revoked_at: REVOKED_AT.toISOString() };
  return [
    tokenNamed("by-admin", { ...revoked, revoked_by: "admin@example.com" }),
    tokenNamed("by-owner", { ...revoked, revoked_by: "alice" }),
    tokenNamed("by-nobody-kept", revoked),
    Object.fromEntries(
      Object.entries(tokenNamed("older-build", revoked)).filter(([field]) => field !== "revoked_by")
    ) as unknown as AgentToken,
    tokenNamed("lapsed-by-admin", {
      ...revoked,
      expires_at: new Date(2026, 11, 2, 6).toISOString(),
      revoked_by: "admin@example.com",
    }),
  ];
}

test("a revoked token's row keeps every cell of a live one, and says when it was revoked and which other person did it", async () => {
  const user = userEvent.setup();
  setSystemTime(new Date(2026, 11, 2, 12));
  answerWhoami({ scopes: ["person", "approve"] });
  const ended = revokedTokens();
  const restore = renderSection([
    tokenNamed("still-live", { expires_at: "2027-11-20T12:00:00Z" }),
    ...ended,
  ]);
  try {
    await user.click(await screen.findByRole("button", { name: "Ended tokens (5)" }));
    const cells = (name: string) =>
      Array.from(screen.getByText(name).closest("tr")?.children ?? [], (cell) => cell.textContent);
    const by = "admin@example.com";
    const on = `Revoked ${dayMonthYear.format(REVOKED_AT)}`;
    await waitFor(() =>
      expect(ended.map(({ name }) => cells(name).slice(6))).toEqual([
        [`${on} by ${by}`],
        [on],
        [on],
        [on],
        [`${on} by ${by}`],
      ])
    );
    const kept = cells("still-live").slice(2, 6);
    expect(kept[3]).toBe(dayMonthYear.format(new Date("2027-11-20T12:00:00Z")));
    for (const { name } of ended) {
      expect(cells(name).slice(2, 6), name).toEqual(
        name === "lapsed-by-admin" ? [...kept.slice(0, 3), "Expired"] : kept
      );
    }
    const at = `Revoked ${REVOKED_AT.toLocaleString()}`;
    expect(
      ended.map(({ name }) =>
        screen
          .getByText(name)
          .closest("tr")
          ?.querySelector('[title^="Revoked"]')
          ?.getAttribute("title")
      )
    ).toEqual([`${at} by ${by}`, `${at} by you`, at, at, `${at} by ${by}`]);
  } finally {
    restore();
  }
});

test("a revoked token's card says Revoked beside its name and, in place of its expiry, when it was revoked and which other person did it; its dialog says when and by whom in full", async () => {
  const user = userEvent.setup();
  setSystemTime(new Date(2026, 11, 2, 12));
  widths.column = 358;
  const whoami = answerWhoami({ scopes: ["person", "approve"] }, { held: true });
  const restore = renderSection(revokedTokens());
  try {
    await user.click(await screen.findByRole("button", { name: "Ended tokens (5)" }));
    const lines = () =>
      Array.from(screen.getByRole("list", { name: "Ended tokens" }).children, (card) =>
        Array.from(card.children, (line) => line.textContent)
      );
    const facts = `Created 3mo ago · Used never · Revoked ${dayMonth.format(REVOKED_AT)}`;
    expect(lines()[0]?.[2], "before the page knows its reader").toBe(facts);

    whoami.release();
    const labels = "Act as youApprove";
    await waitFor(() =>
      expect(lines()).toEqual([
        ["by-adminRevoked", `dsp_by-a0000${labels}`, `${facts} by admin@example.com`],
        ["by-ownerRevoked", `dsp_by-o0000${labels}`, facts],
        ["by-nobody-keptRevoked", `dsp_by-n0000${labels}`, facts],
        ["older-buildRevoked", `dsp_olde0000${labels}`, facts],
        ["lapsed-by-adminRevoked", `dsp_laps0000${labels}`, `${facts} by admin@example.com`],
      ])
    );

    const at = REVOKED_AT.toLocaleString();
    for (const [name, standing] of [
      ["by-admin", `dsp_by-a0000 · revoked ${at} by admin@example.com`],
      ["by-owner", `dsp_by-o0000 · revoked ${at} by you`],
      ["by-nobody-kept", `dsp_by-n0000 · revoked ${at}`],
      ["older-build", `dsp_olde0000 · revoked ${at}`],
      ["lapsed-by-admin", `dsp_laps0000 · revoked ${at} by admin@example.com`],
    ] as const) {
      await user.click(screen.getByRole("button", { name }));
      const dialog = await screen.findByRole("dialog", { name });
      expect(within(dialog).getByText(/^dsp_/).textContent).toBe(standing);
      expect(
        within(within(dialog).getByRole("list", { name: `What ${name} may do` }))
          .getAllByRole("listitem")
          .map((item) => item.textContent)
      ).toEqual(["Act as you", "Approve and control credentials"]);
      await user.click(within(dialog).getByRole("button", { name: "Close" }));
    }
  } finally {
    whoami.release();
    restore();
  }
});

test("the table's need counts when each token was revoked, and a revoker's name once the page knows its reader", async () => {
  const whoami = answerWhoami({ scopes: ["person", "approve"] }, { held: true });
  const restore = renderSection([token, ...revokedTokens()]);
  const revokedCells = () =>
    Array.from(lastCopy?.querySelectorAll("tbody tr") ?? [], (row) => row.lastElementChild)
      .map((cell) => cell?.textContent)
      .slice(1);
  try {
    await screen.findByRole("table", { name: "Agent tokens" });
    const on = `Revoked ${dayMonthYear.format(REVOKED_AT)}`;
    expect(revokedCells()).toEqual([on, on, on, on, on]);

    widths.need = 1073;
    whoami.release();
    await waitFor(() => expect(drawnList()).toBe("cards"));
    const named = `${on} by admin@example.com`;
    expect(revokedCells()).toEqual([named, on, on, on, named]);
  } finally {
    whoami.release();
    restore();
  }
});

test("below the table's width each token is a card of three lines, and its name opens its dialog", async () => {
  const user = userEvent.setup();
  const now = new Date(2026, 11, 2, 12, 0, 0);
  setSystemTime(now);
  widths.column = 358;
  const long = "a".repeat(40).concat(" token name that runs on far past the width of any phone");
  const restore = renderSection([
    tokenNamed(long, {
      created_at: new Date(2026, 8, 2, 12).toISOString(),
      expires_at: new Date(2027, 0, 11, 12).toISOString(),
      last_used_at: new Date(2026, 11, 1, 12).toISOString(),
      scopes: ["person", "approve", "p0", "issue-create"],
    }),
    tokenNamed("soon", { expires_at: new Date(2026, 11, 8, 12).toISOString() }),
    tokenNamed("revoked", {
      expires_at: new Date(2027, 10, 20, 12).toISOString(),
      revoked_at: new Date(2026, 11, 1, 12).toISOString(),
    }),
    tokenNamed("expired", { expires_at: new Date(2026, 11, 1, 12).toISOString() }),
  ]);

  try {
    const cards = await screen.findByRole("list", { name: "Agent tokens" });
    expect(screen.queryByRole("table")).toBeNull();
    const [first, second] = Array.from(cards.children);
    if (first === undefined || second === undefined) throw new Error("the cards are not drawn");
    const lines = Array.from(first.children);
    expect(lines).toHaveLength(3);
    const [name, labels, facts] = lines as [HTMLElement, HTMLElement, HTMLElement];
    expect(
      within(name)
        .getAllByRole("button")
        .map((button) => button.textContent)
    ).toEqual([long, "Edit", "Revoke"]);
    expect(name.querySelector("[title]")?.getAttribute("title")).toBe(`${long} · dsp_aaaa0000`);
    expect(labels.textContent).toBe("dsp_aaaa0000Act as youApproveSet P0Create issues");
    expect(facts.textContent).toBe(
      `Created 3mo ago · Used 1d ago · Expires ${dayMonth.format(new Date(2027, 0, 11, 12))}`
    );
    const soonFacts = second.lastElementChild as HTMLElement;
    expect(soonFacts.textContent).toBe("Created 3mo ago · Used never · Expires in 6 days");
    expect(within(soonFacts).getByText("in 6 days").closest("time")?.className).toBe(
      inlineWarningText
    );

    await user.click(screen.getByRole("button", { name: "Ended tokens (2)" }));
    const ended = screen.getByRole("list", { name: "Ended tokens" });
    expect(
      Array.from(ended.children, (card) => [
        card.firstElementChild?.textContent,
        card.lastElementChild?.textContent,
      ])
    ).toEqual([
      [
        "revokedRevoked",
        `Created 3mo ago · Used never · Revoked ${dayMonth.format(new Date(2026, 11, 1, 12))}`,
      ],
      ["expired", "Created 3mo ago · Used never · Expired"],
    ]);
    expect(ended.textContent).not.toContain(dayMonth.format(new Date(2027, 10, 20, 12)));

    await user.click(within(name).getByRole("button", { name: long }));
    const dialog = await screen.findByRole("dialog", { name: `Edit ${long}` });
    expect(within(dialog).getByRole("heading").textContent).toBe(`Edit ${long}`);
    expect(within(dialog).getByText(/^dsp_aaaa0000 · expires/).textContent).toBe(
      `dsp_aaaa0000 · expires ${dayMonthYear.format(new Date(2027, 0, 11, 12))}, in 40 days`
    );
  } finally {
    restore();
  }
});

test("each block of a new token's settings is a region named as code while its lines run past it", async () => {
  const user = userEvent.setup();
  const sheet = document.createElement("style");
  sheet.textContent = ".overflow-x-auto{overflow-x:auto}";
  document.head.append(sheet);
  const unstub = overflowing("pre");
  const createAgentToken = answerMints();
  const restore = renderSection();
  try {
    await pressNewToken(user, "reviewer");
    await screen.findByText(MINTED);
    await act(async () => {});
    const blocks = screen.getAllByRole("region", { name: SCROLLER_LABELS.code });
    expect(blocks).toHaveLength(2);
    expect(blocks).toEqual([...document.querySelectorAll("pre")]);
  } finally {
    restore();
    createAgentToken.mockRestore();
    unstub();
    sheet.remove();
  }
});

const SET_P0_ALLOWS = "Makes work P0: sets P0, or moves, clears or files work under a P0 issue.";

const MINTED = "dsp_abcdefghijklmnopqrstuvwxyz0123456789-ABCDEFG";

const holdsP0: AgentToken = {
  ...token,
  id: "55555555-5555-5555-5555-555555555555",
  name: "planner",
  prefix: "PlNr5678",
  scopes: ["person", "approve", "p0"],
};

function answerMints(): Mock<typeof api.createAgentToken> {
  return spyOn(api, "createAgentToken").mockImplementation(async (input) => ({
    ...token,
    expires_at: input.expires_at ?? token.expires_at,
    id: "22222222-2222-2222-2222-222222222222",
    name: input.name,
    scopes: input.scopes ?? null,
    token: MINTED,
  }));
}

async function pressNewToken(user: UserEvent, label: string): Promise<void> {
  if (screen.queryByRole("dialog", { name: "New token" }) === null) await openNewToken(user);
  await writeLabel(user, label);
  await user.click(screen.getByRole("button", { name: "Create token" }));
}

test("once whoami names p0, the New token dialog draws Set P0, clear, with the line saying what it allows", async () => {
  const user = userEvent.setup();
  answerWhoami(NAMES_ALL_OPT_IN);
  const restore = renderSection();

  try {
    await openNewToken(user);
    const setP0 = await drawnSetP0Box("new token");
    expect(setP0).not.toBeChecked();
    expect(formHolds()).toEqual(["person", "approve"]);
    expect(
      within(setP0.closest("form") as HTMLFormElement).getByText(SET_P0_ALLOWS)
    ).toBeInTheDocument();
  } finally {
    restore();
  }
});

test("a limited member must select projects and the dialog sends them with its expiry", async () => {
  const identity = Promise.withResolvers<void>();
  const user = userEvent.setup();
  const create = answerMints();
  answerRequests(
    http.get("/api/v2/me", async () => {
      await identity.promise;
      return Response.json(meAnswer(["person", "approve"], "restricted"));
    }),
    http.get("/api/v1/projects", () => Response.json([coreProject]))
  );
  const restore = renderSection();
  try {
    await openNewToken(user);
    const submit = screen.getByRole("button", { name: "Create token" });
    const asked = jest.fn();
    screen.getByLabelText("Label").addEventListener("invalid", asked);
    await user.click(submit);
    expect(asked).toHaveBeenCalledTimes(1);
    await writeLabel(user, "reviewer");
    await user.click(submit);
    expect(asked).toHaveBeenCalledTimes(1);
    expect(create).not.toHaveBeenCalled();
    expect(submit).toHaveAccessibleDescription(
      "Dispatch has not checked which projects the new token needs."
    );
    identity.resolve();
    await screen.findByText("Choose at least one project.");
    expect(submit).toHaveAccessibleDescription("The new token needs a project.");
    await user.click(submit);
    expect(create).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "Projects for new token" }));
    await user.click(await screen.findByRole("option", { name: "CORE" }));
    await user.keyboard("{Escape}");
    await user.click(submit);
    await waitFor(() =>
      expect(create).toHaveBeenCalledWith(
        {
          expires_at: expect.any(String),
          name: "reviewer",
          projects: ["CORE"],
          scopes: ["person", "approve"],
        },
        keyedAttempt
      )
    );
  } finally {
    identity.resolve();
    restore();
    create.mockRestore();
  }
});

test("a press on a project in New token's list, drawn outside the dialog, picks it and leaves the dialog open", async () => {
  const user = userEvent.setup();
  answerRequests(
    http.get("/api/v2/me", () => Response.json(meAnswer(["person", "approve"], "restricted"))),
    http.get("/api/v1/projects", () => Response.json([coreProject]))
  );
  const restore = renderSection();
  try {
    const dialog = await openNewToken(user);
    await user.click(await within(dialog).findByRole("button", { name: "Projects for new token" }));
    const option = await screen.findByRole("option", { name: "CORE" });
    expect(dialog.contains(option), "the list was drawn inside the dialog").toBe(false);
    await user.click(option);
    expect(screen.getByRole("option", { name: "CORE" })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByRole("dialog", { name: "New token" })).toBe(dialog);
    await user.keyboard("{Escape}");
    const backdrop = [...document.querySelectorAll<HTMLElement>("body *")].find((element) =>
      element.classList.contains("bg-backdrop/50")
    );
    expect(backdrop, "the dialog drew no backdrop").toBeDefined();
    await user.click(backdrop as HTMLElement);
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "New token" })).toBeNull());
  } finally {
    restore();
  }
});

test.each([
  { said: "This project is no longer visible.", unseen: undefined },
  {
    said: "Dispatch has not confirmed the new agent token: it may have been made. This project is no longer visible.",
    unseen: "elsewhere",
  },
] as const)(
  "a mint project refusal leaves the dialog open without offering to retry the same input, and says: $said",
  async ({ said, unseen }) => {
    const user = userEvent.setup();
    const refusal = new ApiError(400, {
      code: "TOKEN_PROJECTS_INPUT",
      error: "This project is no longer visible.",
    });
    const create = spyOn(api, "createAgentToken").mockRejectedValue(
      unseen === undefined ? refusal : leftOpenBy(refusal, unseen)
    );
    const restore = renderSection();
    try {
      await openNewToken(user);
      await waitFor(() =>
        expect(screen.getByRole("button", { name: "Create token" })).not.toHaveAttribute(
          "aria-disabled"
        )
      );
      await pressNewToken(user, "reviewer");
      const error = await screen.findByRole("alert");
      expect(error.textContent).toBe(said);
      expect(within(error).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    } finally {
      restore();
      create.mockRestore();
    }
  }
);

test("a mint in doubt that Dispatch then refused keeps the doubt and the refusal once the form shows something else", async () => {
  const user = userEvent.setup();
  const refusal = leftOpenBy(refusedBeforeKey(), "under-key");
  const create = spyOn(api, "createAgentToken").mockRejectedValue(refusal);
  const restore = renderSection();
  try {
    await openNewToken(user);
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Create token" })).not.toHaveAttribute(
        "aria-disabled"
      )
    );
    await pressNewToken(user, "reviewer");
    const alert = await screen.findByRole("alert");
    const said = () => screen.getByRole("alert").querySelector("p")?.textContent;
    expect(said()).toBe(
      stoppedWriteNote("the new agent token", "made", { method: "POST", stopped: refusal })
    );
    expect(within(alert).getByRole("button", { name: "Retry" })).toBeVisible();

    await writeLabel(user, " two");
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    expect(said()).toBe(
      stoppedWriteNote("the new agent token", "made", {
        anew: "Create token sends what the form shows now.",
        stopped: refusal,
      })
    );
  } finally {
    restore();
    create.mockRestore();
  }
});

test("a pending caller read holds the mint until the dialog draws the returned scopes", async () => {
  const user = userEvent.setup();
  const whoami = answerWhoami(NAMES_ALL_OPT_IN, { held: true });
  const createAgentToken = answerMints();
  const restore = renderSection();

  try {
    await openNewToken(user);
    expect(setP0Box("new token")).toBeNull();
    await pressNewToken(user, "reviewer");
    expect(createAgentToken).not.toHaveBeenCalled();
    whoami.release();
    expect(await drawnSetP0Box("new token")).not.toBeChecked();
    expect(formHolds()).toEqual(["person", "approve"]);
    await user.click(screen.getByRole("button", { name: "Create token" }));
    await waitFor(() =>
      expect(createAgentToken).toHaveBeenCalledWith(
        { expires_at: expect.any(String), name: "reviewer", scopes: ["person", "approve"] },
        keyedAttempt
      )
    );
    await screen.findByText(MINTED);
  } finally {
    restore();
    whoami.release();
    createAgentToken.mockRestore();
  }
});

for (const [state, answer] of [
  ["was answered by a build before p0", NAMES_NO_OPT_IN],
  ["failed", "failed"],
] as const) {
  test(`a caller read that ${state} does not offer Set P0 and mints only if it succeeded`, async () => {
    const user = userEvent.setup();
    const whoami = answerWhoami(answer);
    const createAgentToken = answerMints();
    const restore = renderSection([token]);

    try {
      await screen.findByRole("cell", { name: "dsp_AbCdEf12" });
      await waitFor(() => expect(whoami.asked(), "the reads of GET /api/v2/me").toBeGreaterThan(0));
      await openEdit(user, "architect");
      expect(setP0Box("architect")).toBeNull();
      expect(box("Act as you", "architect")).toBeChecked();
      expect(box("Approve and control credentials", "architect")).toBeChecked();
      await user.click(screen.getByRole("button", { name: "Cancel" }));

      await openNewToken(user);
      expect(setP0Box("new token")).toBeNull();
      if (answer === "failed") {
        expect(await screen.findByRole("alert")).toHaveTextContent(
          "Could not check which projects"
        );
        await pressNewToken(user, "reviewer");
        expect(createAgentToken).not.toHaveBeenCalled();
        return;
      }
      await pressNewToken(user, "reviewer");
      await waitFor(() =>
        expect(createAgentToken).toHaveBeenCalledWith(
          { expires_at: expect.any(String), name: "reviewer", scopes: ["person", "approve"] },
          keyedAttempt
        )
      );
      await screen.findByText(MINTED);
      await openEdit(user, "reviewer");
      expect(setP0Box("reviewer")).toBeNull();
      await user.click(screen.getByRole("button", { name: "Cancel" }));
      await openNewToken(user);
      expect(setP0Box("new token")).toBeNull();
      expect(formHolds()).toEqual(["person", "approve"]);
      expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    } finally {
      restore();
      createAgentToken.mockRestore();
    }
  });
}

test("with whoami naming p0, ticking Set P0 and pressing Create token sends person, approve and p0", async () => {
  const user = userEvent.setup();
  answerWhoami(NAMES_ALL_OPT_IN);
  const createAgentToken = answerMints();
  const restore = renderSection();

  try {
    await openNewToken(user);
    await user.click(await drawnSetP0Box("new token"));
    expect(formHolds()).toEqual(["person", "approve", "p0"]);
    await pressNewToken(user, "planner");
    await waitFor(() =>
      expect(createAgentToken).toHaveBeenCalledWith(
        { expires_at: expect.any(String), name: "planner", scopes: ["person", "approve", "p0"] },
        keyedAttempt
      )
    );
    await screen.findByText(MINTED);
  } finally {
    restore();
    createAgentToken.mockRestore();
  }
});

test("with whoami naming p0, a writing token's Edit dialog shows Set P0 as the token holds it, and Save sends the token's whole set with p0", async () => {
  const user = userEvent.setup();
  answerWhoami(NAMES_ALL_OPT_IN);
  const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes").mockImplementation(
    async (id: string, scopes: WritingTokenScope[]) => ({ ...token, id, scopes })
  );
  const restore = renderSection([token, holdsP0]);

  try {
    await screen.findByRole("button", { name: "Edit planner" });
    expect(scopeLabels("planner")).toEqual(["Act as you", "Approve", "Set P0"]);
    await openEdit(user, "planner");
    expect(await drawnSetP0Box("planner")).toBeChecked();
    await user.click(screen.getByRole("button", { name: "Cancel" }));

    await openEdit(user, "architect");
    const architect = await drawnSetP0Box("architect");
    expect(architect).not.toBeChecked();
    await user.click(architect);
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(setAgentTokenScopes).toHaveBeenCalledWith(
        token.id,
        ["person", "approve", "p0"],
        keyedAttempt
      )
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(scopeLabels("architect")).toEqual(["Act as you", "Approve", "Set P0"]);
    for (const call of setAgentTokenScopes.mock.calls) expect(call[1]).not.toContain("read");
  } finally {
    restore();
    setAgentTokenScopes.mockRestore();
  }
});

for (const [state, answer, held] of [
  ["has not answered", NAMES_ALL_OPT_IN, true],
  ["was answered by a build before p0", NAMES_NO_OPT_IN, false],
  ["failed", "failed", false],
] as const) {
  test(`while whoami ${state}, the Edit dialog of a token holding p0 draws no Set P0, and clearing Approve sends person and p0`, async () => {
    const user = userEvent.setup();
    const whoami = answerWhoami(answer, { held });
    const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes").mockImplementation(
      async (id: string, scopes: WritingTokenScope[]) => ({ ...holdsP0, id, scopes })
    );
    const restore = renderSection([holdsP0]);

    try {
      await screen.findByRole("cell", { name: "dsp_PlNr5678" });
      await waitFor(() =>
        expect(whoami.asked(), "the reads of GET /api/v1/whoami").toBeGreaterThan(0)
      );
      await openEdit(user, "planner");
      expect(setP0Box("planner")).toBeNull();
      expect(box("Approve and control credentials", "planner")).toBeChecked();

      await user.click(box("Approve and control credentials", "planner"));
      await user.click(screen.getByRole("button", { name: "Save" }));
      await waitFor(() =>
        expect(setAgentTokenScopes).toHaveBeenCalledWith(holdsP0.id, ["person", "p0"], keyedAttempt)
      );
      await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
      expect(scopeLabels("planner")).toEqual(["Act as you", "Set P0"]);
    } finally {
      restore();
      whoami.release();
      setAgentTokenScopes.mockRestore();
    }
  });
}

test("with whoami naming p0, a read-only token's Edit dialog offers no Set P0 box", async () => {
  const user = userEvent.setup();
  answerWhoami(NAMES_ALL_OPT_IN);
  const reader: AgentToken = {
    ...token,
    id: "33333333-3333-3333-3333-333333333333",
    name: "reader",
    scopes: ["read", "person"],
  };
  const restore = renderSection([reader, token]);

  try {
    await openEdit(user, "architect");
    expect(await drawnSetP0Box("architect")).not.toBeChecked();
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await openEdit(user, "reader");
    expect(setP0Box("reader")).toBeNull();
    const shown = screen.getByRole("list", { name: "What reader may do" });
    expect(Array.from(shown.querySelectorAll("li"), (item) => item.textContent)).toEqual([
      "Act as you",
      "Read only",
    ]);
  } finally {
    restore();
  }
});

test("with whoami naming p0, the New token dialog after a mint with Set P0 ticked opens again at person and approve, with Set P0 clear", async () => {
  const user = userEvent.setup();
  answerWhoami(NAMES_ALL_OPT_IN);
  const createAgentToken = answerMints();
  const restore = renderSection();

  try {
    await openNewToken(user);
    await user.click(await drawnSetP0Box("new token"));
    expect(formHolds()).toEqual(["person", "approve", "p0"]);
    await pressNewToken(user, "planner");
    await waitFor(() => expect(createAgentToken).toHaveBeenCalledTimes(1));
    await screen.findByText(MINTED);

    await openNewToken(user);
    expect(formHolds()).toEqual(["person", "approve"]);
    expect(setP0Box("new token")).not.toBeChecked();
  } finally {
    restore();
    createAgentToken.mockRestore();
  }
});

test("whoami can offer Create issues without Set P0, and the New token dialog still starts with person and approve", async () => {
  const user = userEvent.setup();
  answerWhoami({ scopes: ["person", "approve", "issue-create"] });
  const restore = renderSection();

  try {
    await openNewToken(user);
    const createIssues = await drawnIssueCreateBox("new token");
    expect(createIssues).not.toBeChecked();
    expect(setP0Box("new token")).toBeNull();
    expect(formHolds()).toEqual(["person", "approve"]);
  } finally {
    restore();
  }
});

for (const row of [
  {
    name: "alone",
    press: ["person"],
    scopes: ["issue-create"],
    labels: ["Create issues"],
  },
  {
    name: "beside person",
    press: ["approve"],
    scopes: ["person", "issue-create"],
    labels: ["Act as you", "Create issues"],
  },
  {
    name: "beside person and approve",
    press: [],
    scopes: ["person", "approve", "issue-create"],
    labels: ["Act as you", "Approve", "Create issues"],
  },
] as const) {
  test(`the New token dialog grants issue-create ${row.name} only when ticked, and opens again at the unchanged defaults`, async () => {
    const user = userEvent.setup();
    answerWhoami(NAMES_ALL_OPT_IN);
    const createAgentToken = spyOn(api, "createAgentToken")
      .mockResolvedValueOnce({
        ...token,
        id: "22222222-2222-2222-2222-222222222222",
        name: "creator",
        scopes: [...row.scopes],
        token: MINTED,
      })
      .mockResolvedValueOnce({
        ...token,
        id: "44444444-4444-4444-4444-444444444444",
        name: "default",
        token: "dsp_default",
      });
    const restore = renderSection();

    try {
      await openNewToken(user);
      await user.click(await drawnIssueCreateBox("new token"));
      for (const scope of row.press) await user.click(box(LABELS[scope], "new token"));
      expect(formHolds()).toEqual([...row.scopes]);
      await pressNewToken(user, "creator");
      await waitFor(() =>
        expect(createAgentToken).toHaveBeenCalledWith(
          { expires_at: expect.any(String), name: "creator", scopes: [...row.scopes] },
          keyedAttempt
        )
      );
      await screen.findByText(MINTED);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(scopeLabels("creator")).toEqual([...row.labels]);

      await openNewToken(user);
      expect(formHolds()).toEqual(["person", "approve"]);
      expect(issueCreateBox("new token")).not.toBeChecked();
      expect(setP0Box("new token")).not.toBeChecked();
      expect(screen.getByLabelText<HTMLInputElement>("Label").value).toBe("");
      await pressNewToken(user, "default");
      await waitFor(() =>
        expect(createAgentToken).toHaveBeenNthCalledWith(
          2,
          { expires_at: expect.any(String), name: "default", scopes: ["person", "approve"] },
          keyedAttempt
        )
      );
      await screen.findByText("dsp_default");
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(scopeLabels("default")).toEqual(["Act as you", "Approve"]);
      expect(scopeLabels("creator")).toEqual([...row.labels]);
      expect(createAgentToken).toHaveBeenCalledTimes(2);
    } finally {
      restore();
      createAgentToken.mockRestore();
    }
  });
}

test("a token's Edit dialog removes and restores issue-create, and each Save sends the whole set", async () => {
  const user = userEvent.setup();
  answerWhoami(NAMES_ALL_OPT_IN);
  const creator: AgentToken = { ...token, scopes: ["person", "approve", "issue-create"] };
  const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes")
    .mockResolvedValueOnce({ ...creator, scopes: ["person", "approve"] })
    .mockResolvedValueOnce(creator);
  const restore = renderSection([creator]);

  try {
    await screen.findByRole("button", { name: "Edit architect" });
    expect(scopeLabels("architect")).toEqual(["Act as you", "Approve", "Create issues"]);

    await openEdit(user, "architect");
    const createIssues = await drawnIssueCreateBox("architect");
    expect(createIssues).toBeChecked();
    await user.click(createIssues);
    expect(issueCreateBox("architect")).not.toBeChecked();
    expect(setAgentTokenScopes).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(setAgentTokenScopes).toHaveBeenNthCalledWith(
        1,
        token.id,
        ["person", "approve"],
        keyedAttempt
      )
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(scopeLabels("architect")).toEqual(["Act as you", "Approve"]);

    await openEdit(user, "architect");
    expect(await drawnIssueCreateBox("architect")).not.toBeChecked();
    await user.click(box(LABELS["issue-create"], "architect"));
    expect(setAgentTokenScopes).toHaveBeenCalledTimes(1);
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(setAgentTokenScopes).toHaveBeenNthCalledWith(
        2,
        token.id,
        ["person", "approve", "issue-create"],
        keyedAttempt
      )
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(scopeLabels("architect")).toEqual(["Act as you", "Approve", "Create issues"]);

    await openEdit(user, "architect");
    expect(await drawnIssueCreateBox("architect")).toBeChecked();
    expect(box(LABELS.person, "architect")).toBeChecked();
    expect(box(LABELS.approve, "architect")).toBeChecked();
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(setAgentTokenScopes).toHaveBeenCalledTimes(2);
  } finally {
    restore();
    setAgentTokenScopes.mockRestore();
  }
});

for (const [state, answer, held] of [
  ["has not answered", NAMES_ALL_OPT_IN, true],
  ["names p0 but no issue-create", NAMES_NO_ISSUE_CREATE, false],
  ["names neither opt-in scope", NAMES_NO_OPT_IN, false],
  ["failed", "failed", false],
] as const) {
  test(`while whoami ${state}, Settings hides Create issues and keeps held issue-create when Save changes Approve`, async () => {
    const user = userEvent.setup();
    const whoami = answerWhoami(answer, { held });
    const creator: AgentToken = {
      ...holdsP0,
      scopes: ["person", "approve", "p0", "issue-create"],
    };
    const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes").mockResolvedValue({
      ...creator,
      scopes: ["person", "p0", "issue-create"],
    });
    const createAgentToken = answerMints();
    const restore = renderSection([creator]);

    try {
      await screen.findByRole("cell", { name: "dsp_PlNr5678" });
      await waitFor(() => expect(whoami.asked()).toBeGreaterThan(0));
      await openEdit(user, "planner");
      expect(issueCreateBox("planner")).toBeNull();
      await user.click(box(LABELS.approve, "planner"));
      expect(setAgentTokenScopes).not.toHaveBeenCalled();
      await user.click(screen.getByRole("button", { name: "Save" }));
      await waitFor(() =>
        expect(setAgentTokenScopes).toHaveBeenCalledWith(
          creator.id,
          ["person", "p0", "issue-create"],
          keyedAttempt
        )
      );
      await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
      expect(scopeLabels("planner")).toEqual(["Act as you", "Set P0", "Create issues"]);

      await openNewToken(user);
      expect(issueCreateBox("new token")).toBeNull();
      await pressNewToken(user, "default");
      if (held || answer === "failed") {
        expect(createAgentToken).not.toHaveBeenCalled();
        if (held) {
          whoami.release();
          expect(await drawnIssueCreateBox("new token")).not.toBeChecked();
        }
        return;
      }
      await waitFor(() =>
        expect(createAgentToken).toHaveBeenCalledWith(
          { expires_at: expect.any(String), name: "default", scopes: ["person", "approve"] },
          keyedAttempt
        )
      );
      await screen.findByText(MINTED);
      expect(scopeLabels("default")).toEqual(["Act as you", "Approve"]);
      await openNewToken(user);
      expect(issueCreateBox("new token")).toBeNull();
      expect(formHolds()).toEqual(["person", "approve"]);

      await user.click(screen.getByRole("button", { name: "Cancel" }));
      await openEdit(user, "planner");
      expect(box(LABELS.approve, "planner")).not.toBeChecked();
      if (held) {
        expect(await drawnIssueCreateBox("planner")).toBeChecked();
        expect(await drawnSetP0Box("planner")).toBeChecked();
      } else {
        expect(issueCreateBox("planner")).toBeNull();
      }
    } finally {
      restore();
      whoami.release();
      setAgentTokenScopes.mockRestore();
      createAgentToken.mockRestore();
    }
  });
}

test("a read-only token's Edit dialog never offers Create issues even when whoami names it", async () => {
  const user = userEvent.setup();
  answerWhoami(NAMES_ALL_OPT_IN);
  const reader: AgentToken = { ...token, name: "reader", scopes: ["read", "person"] };
  const restore = renderSection([reader]);

  try {
    await openNewToken(user);
    await drawnIssueCreateBox("new token");
    await user.click(screen.getByRole("button", { name: "Cancel" }));

    const dialog = await openEdit(user, "reader");
    expect(issueCreateBox("reader")).toBeNull();
    expect(within(dialog).queryByRole("checkbox")).toBeNull();
    expect(
      within(screen.getByRole("list", { name: "What reader may do" })).queryByRole("checkbox")
    ).toBeNull();
    expect(within(dialog).queryByRole("button", { name: "Save" })).toBeNull();
  } finally {
    restore();
  }
});

function madeAt(id: string, name: string, offsetMs: number): AgentToken {
  return { ...token, created_at: new Date(Date.now() + offsetMs).toISOString(), id, name };
}

async function mintLostWith(
  user: UserEvent,
  listed: AgentToken[],
  confirmAnswers: boolean[] = [],
  boxes: readonly DispatchTokenScope[] = [],
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  const now = Date.now();
  const listAgentTokens = spyOn(api, "listAgentTokens")
    .mockResolvedValueOnce(listed.filter((made) => Date.parse(made.created_at) <= now))
    .mockResolvedValue(listed);
  const lostMint = Promise.withResolvers<never>();
  const createAgentToken = spyOn(api, "createAgentToken")
    .mockReturnValueOnce(lostMint.promise)
    .mockResolvedValue({ ...token, id: "replacement", name: "reviewer", token: "dsp_replacement" });
  const revokeAgentToken = spyOn(api, "revokeAgentToken").mockResolvedValue();
  const asked: string[] = [];
  const originalConfirm = window.confirm;
  window.confirm = (message?: string) => {
    asked.push(message ?? "");
    return confirmAnswers.shift() ?? false;
  };
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const { rerender, unmount } = render(
    <QueryClientProvider client={queryClient}>
      {}
      <main>
        <AgentTokensSection />
      </main>
    </QueryClientProvider>
  );
  await screen.findAllByRole("cell", { name: "dsp_AbCdEf12" });
  await openNewToken(user);
  await writeLabel(user, "reviewer");
  for (const scope of boxes) await user.click(box(LABELS[scope], "new token"));
  await waitFor(() =>
    expect(screen.getByRole("button", { name: "Create token" })).not.toHaveAttribute(
      "aria-disabled"
    )
  );
  await user.click(screen.getByRole("button", { name: "Create token" }));
  await act(async () => {
    lostMint.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }));
  });
  await screen.findByTestId("landed-without-answer");
  return {
    asked,
    createAgentToken,
    fail: () => rerender(<ReplacingError label="Try the page again" />),
    listAgentTokens,
    queryClient,
    restore: () => {
      cleanup();
      queryClient.clear();
      window.confirm = originalConfirm;
      listAgentTokens.mockRestore();
      createAgentToken.mockRestore();
      revokeAgentToken.mockRestore();
    },
    revokeAgentToken,
    unmount,
    user,
  };
}

test("an error that takes the page's place takes the focus from the line that a lost token's replacement gave it to", async () => {
  const lost = { ...madeAt("lost", "reviewer", 60_000), projects: ["CORE"] };
  answerRequests(http.get("/api/v1/projects", () => Response.json([coreProject])));
  const user = userEvent.setup();
  const page = await mintLostWith(user, [lost, token], [true]);
  try {
    const replace = await screen.findByRole("button", { name: "Revoke it and mint another" });
    await waitFor(() => expect(replace).not.toHaveAttribute("aria-disabled"));
    act(() => replace.focus());
    await user.keyboard("{Enter}");
    await screen.findByText("dsp_replacement");
    await afterFrameAndTasks();
    page.fail();
    expect(screen.getByRole("button", { name: "Try the page again" })).toHaveFocus();
  } finally {
    disarm();
    endPressOnLeaving();
    page.restore();
  }
});

function confirmFor(made: AgentToken): string {
  return `Revoke “${made.name}”, created ${new Date(made.created_at).toLocaleString()}? Agents using it stop working at once, and a new token “${made.name}” is minted in its place.`;
}

test("a mint answered KEY_COMMITTED offers the one token made since the press, confirmed first", async () => {
  jest.useFakeTimers();
  const older = madeAt("older", "reviewer", -86_400_000);
  const lost = { ...madeAt("lost", "reviewer", 60_000), projects: ["CORE"] };
  answerRequests(http.get("/api/v1/projects", () => Response.json([coreProject])));
  const page = await mintLostWith(userOnFakeClock(), [lost, older, token], [false, true]);

  try {
    expect(screen.getByTestId("landed-without-answer").textContent).toBe(
      "Token “reviewer” was made, but Dispatch lost its answer, so it may take a moment to appear. Its value is shown only once and was lost with the answer."
    );
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    // submitted with no control pressed: user-event has no form for submit.
    await openNewToken(page.user);
    const label = screen.getByLabelText<HTMLInputElement>("Label");
    expect(label.value).toBe("");
    fireEvent.submit(label.closest("form") as HTMLFormElement);
    await tick(20);
    expect(page.createAgentToken).toHaveBeenCalledTimes(1);
    await page.user.click(screen.getByRole("button", { name: "Cancel" }));

    const replace = await screen.findByRole("button", { name: "Revoke it and mint another" });
    await page.user.click(replace);
    expect(page.asked).toEqual([confirmFor(lost)]);
    await tick(20);
    expect(page.revokeAgentToken).not.toHaveBeenCalled();

    const revoked = Promise.withResolvers<void>();
    page.revokeAgentToken.mockReturnValueOnce(revoked.promise);
    await page.user.click(replace);
    await waitFor(() => expect(page.revokeAgentToken).toHaveBeenCalledWith(lost.id, keyedAttempt));
    await act(async () => {
      revoked.resolve();
    });
    await waitFor(() => expect(page.createAgentToken).toHaveBeenCalledTimes(2));
    expect(page.createAgentToken.mock.calls[1]?.[0]).toEqual({
      expires_at: lost.expires_at,
      name: "reviewer",
      projects: ["CORE"],
      scopes: ["person", "approve"],
    });
    expect(await screen.findByText("dsp_replacement")).toBeDefined();
    expect(screen.queryByTestId("landed-without-answer")).not.toBeInTheDocument();
    expect(page.revokeAgentToken).toHaveBeenCalledTimes(1);
  } finally {
    realClock();
    page.restore();
  }
});

test("recovery does not offer a scoped revocation until a failed project read succeeds", async () => {
  const original = { ...madeAt("lost", "reviewer", 60_000), projects: ["CORE"] };
  const gate = Promise.withResolvers<void>();
  let reads = 0;
  answerRequests(
    http.get("/api/v1/projects", async () => {
      if (++reads === 1) {
        await gate.promise;
        return Response.json({ code: "INTERNAL", error: "Unavailable" }, { status: 500 });
      }
      return Response.json([coreProject]);
    })
  );
  const user = userEvent.setup();
  const page = await mintLostWith(user, [original, token]);
  try {
    await screen.findByText("Checking the token's projects…");
    expect(screen.queryByText(/select a project and make a new token/i)).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Revoke it and mint another" })
    ).not.toBeInTheDocument();
    gate.resolve();
    const error = await screen.findByRole("alert");
    expect(error).toHaveTextContent("Could not check the token's projects.");
    expect(
      screen.queryByRole("button", { name: "Revoke it and mint another" })
    ).not.toBeInTheDocument();
    await user.click(within(error).getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("button", { name: "Revoke it and mint another" })).toBeVisible();
    expect(page.revokeAgentToken).not.toHaveBeenCalled();
  } finally {
    gate.resolve();
    page.restore();
  }
});

test("Revoke it and mint another stays beside the error when its check of the projects gets no answer, sends nothing, and goes when Dispatch refuses the projects", async () => {
  const original = { ...madeAt("lost", "reviewer", 60_000), projects: ["CORE"] };
  let failure: ApiError | undefined;
  answerRequests(
    http.get("/api/v1/projects", () =>
      failure === undefined
        ? Response.json([coreProject])
        : Response.json({ error: failure.message }, { status: failure.status })
    )
  );
  const user = userEvent.setup();
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const page = await mintLostWith(user, [original, token], [true], [], queryClient);
  const unchecked = "Could not check the token's projects.";
  try {
    const replace = await screen.findByRole("button", { name: "Revoke it and mint another" });
    failure = noAnswer();
    act(() => replace.focus());
    await user.keyboard("{Enter}");
    const line = (await screen.findByText(unchecked)).closest<HTMLElement>('[role="alert"]');
    if (line === null) throw new Error("the failed check stands in no alert");
    await waitFor(() => expect(replace).not.toHaveAttribute("aria-disabled"));
    expect(focusedName(replace, "the button")).toBe("the button");
    expect(page.asked).toHaveLength(1);
    expect(page.revokeAgentToken).not.toHaveBeenCalled();
    expect(page.createAgentToken).toHaveBeenCalledTimes(1);

    failure = undefined;
    await user.click(within(line).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.queryByText(unchecked)).toBeNull());
    expect(replace).toBeInTheDocument();

    failure = refusal();
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects"] }));
    expect(replace).not.toBeInTheDocument();
    expect(screen.getByText(unchecked)).toBeVisible();
    expect(page.revokeAgentToken).not.toHaveBeenCalled();
  } finally {
    page.restore();
  }
});

test("recovery does not revoke a token when the fresh project list no longer names its project", async () => {
  const original = { ...madeAt("lost", "reviewer", 60_000), projects: ["CORE"] };
  let visible = true;
  answerRequests(http.get("/api/v1/projects", () => Response.json(visible ? [coreProject] : [])));
  const user = userEvent.setup();
  const page = await mintLostWith(user, [original, token], [true]);
  try {
    const replace = await screen.findByRole("button", { name: "Revoke it and mint another" });
    visible = false;
    await user.click(replace);
    await screen.findByText(/select a project and make a new token/i);
    expect(page.revokeAgentToken).not.toHaveBeenCalled();
  } finally {
    page.restore();
  }
});

test("Revoke it and mint another, pressed twice with no network, revokes the token once and mints one more", async () => {
  const original = { ...madeAt("lost", "reviewer", 60_000), projects: ["CORE"] };
  answerRequests(http.get("/api/v1/projects", () => Response.json([coreProject])));
  const user = userEvent.setup();
  const page = await mintLostWith(user, [original, token], [true, true]);
  try {
    const replace = await screen.findByRole("button", { name: "Revoke it and mint another" });
    await waitFor(() => expect(replace).not.toHaveAttribute("aria-disabled"));
    act(() => onlineManager.setOnline(false));
    act(() => replace.focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    await user.keyboard("{Enter}");
    const held = replace.getAttribute("aria-disabled");
    const focused = focusedName(replace, "the button");

    act(() => onlineManager.setOnline(true));
    await screen.findByText("dsp_replacement");
    await afterFrameAndTasks();
    expect(page.revokeAgentToken.mock.calls.map(([id]) => id)).toEqual(["lost"]);
    expect(page.createAgentToken).toHaveBeenCalledTimes(2);
    expect(page.asked).toHaveLength(1);
    expect({ focused, held }).toEqual({ focused: "the button", held: "true" });
  } finally {
    act(() => onlineManager.setOnline(true));
    page.restore();
  }
});

test.each([
  ["still send", "gets no answer", noAnswer, { minted: 3, revoked: 1 }],
  ["send nothing", "is refused", refusal, { minted: 1, revoked: 0 }],
] as const)(
  "Create token and the replacement of a lost token %s when a later read of the reader's rights %s",
  async (_send, _read, error, sent) => {
    const user = userEvent.setup();
    const page = await mintLostWith(user, [madeAt("lost", "reviewer", 60_000), token], [true]);
    const getMe = spyOn(api, "getMe").mockRejectedValue(error());
    try {
      const replace = await screen.findByRole("button", { name: "Revoke it and mint another" });
      await act(() => page.queryClient.invalidateQueries({ queryKey: meQuery().queryKey }));
      expect(getMe).toHaveBeenCalled();
      await user.click(replace);
      await afterFrameAndTasks();
      await pressNewToken(user, "planner");
      await afterFrameAndTasks();
      expect({
        minted: page.createAgentToken.mock.calls.length,
        revoked: page.revokeAgentToken.mock.calls.length,
      }).toEqual(sent);
    } finally {
      page.restore();
      getMe.mockRestore();
    }
  }
);

test("leaving Settings during the replacement's project read starts neither write", async () => {
  const original = { ...madeAt("lost", "reviewer", 60_000), projects: ["CORE"] };
  const requested = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([coreProject]);
  const user = userEvent.setup();
  const page = await mintLostWith(user, [original, token], [true]);
  try {
    const replace = await screen.findByRole("button", { name: "Revoke it and mint another" });
    await waitFor(() => expect(replace).not.toHaveAttribute("aria-disabled", "true"));
    listProjects.mockImplementationOnce(async () => {
      requested.resolve();
      await release.promise;
      return [coreProject];
    });
    const fetchQuery = spyOn(page.queryClient, "fetchQuery");
    const writesBefore = page.queryClient.getMutationCache().getAll().length;
    await user.click(replace);
    await requested.promise;
    expect(page.asked).toHaveLength(1);
    expect(fetchQuery).toHaveBeenCalledTimes(1);
    expect(page.revokeAgentToken).not.toHaveBeenCalled();
    cleanup();
    await act(async () => {
      release.resolve();
      expect(await fetchQuery.mock.results[0]?.value).toEqual([coreProject]);
    });
    expect(page.queryClient.getMutationCache().getAll()).toHaveLength(writesBefore);
    expect(page.revokeAgentToken).not.toHaveBeenCalled();
    expect(page.createAgentToken).toHaveBeenCalledTimes(1);
  } finally {
    release.resolve();
    page.restore();
    listProjects.mockRestore();
  }
});

test("leaving Settings during a scoped replacement revoke does not mint", async () => {
  const original = { ...madeAt("lost", "reviewer", 60_000), projects: ["CORE"] };
  answerRequests(http.get("/api/v1/projects", () => Response.json([coreProject])));
  const user = userEvent.setup();
  const page = await mintLostWith(user, [original, token], [true]);
  const revoked = Promise.withResolvers<void>();
  page.revokeAgentToken.mockReturnValueOnce(revoked.promise);
  try {
    const replace = await screen.findByRole("button", { name: "Revoke it and mint another" });
    await waitFor(() => expect(replace).not.toHaveAttribute("aria-disabled", "true"));
    await user.click(replace);
    await waitFor(() =>
      expect(page.revokeAgentToken).toHaveBeenCalledWith(original.id, keyedAttempt)
    );
    expect(page.createAgentToken).toHaveBeenCalledTimes(1);
    page.unmount();
    await act(async () => {
      revoked.resolve();
      await settle();
    });
    expect(page.createAgentToken).toHaveBeenCalledTimes(1);
  } finally {
    revoked.resolve();
    page.restore();
  }
});

test("leaving Settings while the replacement revoke is pending does not mint another token", async () => {
  const lost = madeAt("lost", "reviewer", 60_000);
  const page = await mintLostWith(userEvent.setup(), [lost, token], [true]);
  const revoked = Promise.withResolvers<void>();
  page.revokeAgentToken.mockReturnValueOnce(revoked.promise);
  page.createAgentToken.mockClear();

  try {
    await page.user.click(
      await screen.findByRole("button", { name: "Revoke it and mint another" })
    );
    await waitFor(() => expect(page.revokeAgentToken).toHaveBeenCalledWith(lost.id, keyedAttempt));
    page.unmount();
    await act(async () => {
      revoked.resolve();
      await settle();
    });
    expect(page.createAgentToken).not.toHaveBeenCalled();
  } finally {
    page.restore();
  }
});

test("a lost mint with no token made since the press says so and revokes nothing", async () => {
  const older = madeAt("older", "reviewer", -86_400_000);
  const revoked = { ...madeAt("revoked", "reviewer", 60_000), revoked_at: "2099-01-01T00:00:00Z" };
  const page = await mintLostWith(userEvent.setup(), [older, revoked, token]);

  try {
    expect(
      await screen.findByText(
        "No live token “reviewer” made since you pressed Create token is listed, so none was revoked."
      )
    ).toBeDefined();
    expect(
      screen.queryByRole("button", { name: "Revoke it and mint another" })
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: /^Revoke the one created/ })
    ).not.toBeInTheDocument();
    expect(page.asked).toEqual([]);
    expect(page.revokeAgentToken).not.toHaveBeenCalled();
  } finally {
    page.restore();
  }
});

test("a lost mint with several tokens made since the press lists them and revokes the one picked", async () => {
  const first = madeAt("first", "reviewer", 60_000);
  const second = madeAt("second", "reviewer", 120_000);
  const page = await mintLostWith(userEvent.setup(), [first, second, token], [true]);

  try {
    expect(
      await screen.findByText(
        "2 live tokens “reviewer” were made since you pressed Create token. Pick the one to revoke:"
      )
    ).toBeDefined();
    const picks = screen.getAllByRole("button", { name: /^Revoke the one created/ });
    const made = [second, first].map((each) => new Date(each.created_at).toLocaleString());
    expect(picks.map((pick) => pick.getAttribute("aria-label"))).toEqual(
      made.map((at) => `Revoke the one created ${at}`)
    );
    expect(picks.map((pick) => pick.nextElementSibling?.textContent)).toEqual(made);
    expect(
      screen.queryByRole("button", { name: "Revoke it and mint another" })
    ).not.toBeInTheDocument();

    await page.user.click(picks[1] as HTMLElement);
    expect(page.asked).toEqual([confirmFor(first)]);
    await waitFor(() => expect(page.revokeAgentToken).toHaveBeenCalledWith(first.id, keyedAttempt));
    await waitFor(() => expect(page.createAgentToken).toHaveBeenCalledTimes(2));
    expect(page.revokeAgentToken).toHaveBeenCalledTimes(1);
  } finally {
    page.restore();
  }
});

const revokedChoiceTime = new Date("2099-01-01T00:01:00Z").toLocaleString();
for (const count of [2, 3]) {
  for (const notifyListFirst of [true, false]) {
    test(`Revoke the one created ${revokedChoiceTime}, of ${count}, the list told ${notifyListFirst ? "before" : "after"} the mint, hands the focus on once its write lands`, async () => {
      const candidates = Array.from({ length: count }, (_, index) => ({
        ...token,
        created_at: `2099-01-01T00:0${count - index}:00Z`,
        id: `candidate-${index}`,
        name: "reviewer",
      }));
      const page = await mintLostWith(userEvent.setup(), [...candidates, token], [true]);
      const revoke = Promise.withResolvers<void>();
      const mint = Promise.withResolvers<CreatedAgentToken>();
      page.revokeAgentToken.mockReturnValue(revoke.promise);
      page.createAgentToken.mockReturnValue(mint.promise);
      const stopFixup = emulateChromiumFocusFixup();
      const choice = await screen.findByRole("button", {
        name: `Revoke the one created ${revokedChoiceTime}`,
      });
      act(() => choice.focus());
      await page.user.keyboard("{Enter}");
      const notifications = holdNotifications();
      try {
        await waitFor(() => expect(page.revokeAgentToken).toHaveBeenCalledTimes(1));
        await act(async () => revoke.resolve());
        if (notifyListFirst) {
          notifications.tell();
          await afterFrameAndTasks();
        }
        await waitFor(() => expect(page.createAgentToken).toHaveBeenCalledTimes(2));
        expect(choice).toBeInTheDocument();
        expect(document.activeElement).toBe(choice);
        expectWords(choice, {
          name: `Revoking the one created ${revokedChoiceTime}`,
          words: "Revoking the one created…",
        });
        await act(async () =>
          mint.resolve({ ...token, id: "replacement", name: "reviewer", token: "dsp_replacement" })
        );
        notifications.tell();
        await screen.findByText("dsp_replacement");
        expect(choice).not.toBeInTheDocument();
        await afterFrameAndTasks();
        expect(document.activeElement).toBe(
          screen.getByText("Copy this token now. It will not be shown again.")
        );
      } finally {
        notifications.tell();
        stopFixup();
        page.restore();
      }
    });
  }
}

test.each([
  {
    busy: undefined,
    name: "Save",
    open: async (user: UserEvent) => {
      await openEdit(user, "architect");
      await user.click(box("Approve and control credentials", "architect"));
    },
  },
  {
    busy: { name: "Revoking architect", words: "Revoking…" },
    name: "Revoke architect",
    open: async (_user: UserEvent) => {},
  },
  {
    busy: undefined,
    name: "Create token",
    open: async (user: UserEvent) => {
      await openNewToken(user);
      await writeLabel(user, "reviewer");
    },
  },
] as const)(
  "$name, held while its write is out, keeps the focus, and a second press sends nothing",
  async ({ busy, name, open }) => {
    const user = userEvent.setup();
    const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([
      { ...token, scopes: ["person"] },
      tokenNamed("builder"),
    ]);
    const answer = Promise.withResolvers<never>();
    const writes = [
      spyOn(api, "setAgentTokenScopes").mockReturnValue(answer.promise),
      spyOn(api, "revokeAgentToken").mockReturnValue(answer.promise),
      spyOn(api, "createAgentToken").mockReturnValue(answer.promise),
    ];
    const originalConfirm = window.confirm;
    window.confirm = () => true;
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    try {
      render(
        <QueryClientProvider client={queryClient}>
          <AgentTokensSection />
        </QueryClientProvider>
      );
      await screen.findByRole("cell", { name: "dsp_AbCdEf12" });
      await open(user);
      const pressed = screen.getByRole("button", { name });
      await pressHeld(user, pressed, {
        busy,
        name,
        sent: () => writes.reduce((count, write) => count + write.mock.calls.length, 0),
      });
      expect(document.activeElement).toHaveAttribute("aria-busy", "true");
      if (name === "Save") {
        const approve = box("Approve and control credentials", "architect");
        expect(approve.getAttribute("aria-disabled")).toBe("true");
        await user.click(approve);
        expect(approve).toBeChecked();
      }
      if (name === "Revoke architect") {
        const other = "Revoke builder";
        expectWords(screen.getByRole("button", { name: other }), { name: other, words: "Revoke" });
        await act(async () => answer.reject(REFUSED));
        await waitFor(() => expect(pressed).not.toHaveAttribute("aria-disabled"));
        expectWords(pressed, { name, words: "Revoke" });
      }
    } finally {
      await act(async () => answer.reject(REFUSED));
      cleanup();
      queryClient.clear();
      window.confirm = originalConfirm;
      listAgentTokens.mockRestore();
      for (const write of writes) write.mockRestore();
    }
  }
);

test("a refused scope change says so in its Edit dialog and keeps the reader's boxes", async () => {
  const user = userEvent.setup();
  const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes").mockRejectedValue(
    new ApiError(403, { code: "OAUTH_SCOPE_REQUIRED", error: "the credential lacks approve" })
  );
  const restore = renderSection([{ ...token, scopes: ["person"] }]);

  try {
    const dialog = await openEdit(user, "architect");
    await user.click(box("Approve and control credentials", "architect"));
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    const refusal = await within(dialog).findByRole("alert");
    expect(refusal.querySelector("p")?.textContent).toBe(
      "Couldn't change what architect may do — the credential lacks approve"
    );
    expect(within(refusal).getByRole("button", { name: "Retry" })).toBeDefined();
    expect(box("Approve and control credentials", "architect")).toBeChecked();
    expect(screen.queryByRole("list", { name: "Scopes of architect" })).toBeNull();
    expect(scopeLabels("architect", { hidden: true })).toEqual(["Act as you"]);
  } finally {
    restore();
    setAgentTokenScopes.mockRestore();
  }
});

test("Enter in a scope box of a new token keeps the focus in the box while the token is made", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<CreatedAgentToken>();
  const createAgentToken = spyOn(api, "createAgentToken").mockReturnValue(answer.promise);
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([]);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={queryClient}>
        <AgentTokensSection />
      </QueryClientProvider>
    );
    await screen.findByText("No agent tokens yet.");
    await openNewToken(user);
    await writeLabel(user, "reviewer");
    const checkbox = box("Act as you", "new token");
    await pressHeld(user, checkbox, {
      name: "Act as you (new token)",
      sent: () => createAgentToken.mock.calls.length,
    });
    expect(checkbox).toBeChecked();
    await user.keyboard(" ");
    expect(checkbox).toBeChecked();
    expect(checkbox).toHaveAccessibleName("Act as you (new token)");
    expect(screen.getByRole("button", { name: "Creating token…" })).toHaveAttribute(
      "aria-busy",
      "true"
    );
  } finally {
    await act(async () => answer.reject(new ApiError(403, { code: "FORBIDDEN", error: "no" })));
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
    createAgentToken.mockRestore();
  }
});

test("the list of projects for a new token stays shut while the token is made", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<CreatedAgentToken>();
  const createAgentToken = spyOn(api, "createAgentToken").mockReturnValue(answer.promise);
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([]);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={queryClient}>
        <AgentTokensSection />
      </QueryClientProvider>
    );
    await screen.findByText("No agent tokens yet.");
    const dialog = await openNewToken(user);
    await writeLabel(user, "reviewer");
    const projects = within(dialog).getByRole("button", { name: "Projects for private access" });
    await user.click(projects);
    expect(await screen.findByRole("combobox", { name: "Search projects" })).toBeVisible();
    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(screen.queryByRole("combobox", { name: "Search projects" })).toBeNull()
    );
    await user.click(screen.getByRole("button", { name: "Create token" }));
    await screen.findByRole("button", { name: "Creating token…" });
    await user.click(projects);
    expect(projects).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("combobox", { name: "Search projects" })).toBeNull();
  } finally {
    await act(async () => answer.reject(new ApiError(403, { code: "FORBIDDEN", error: "no" })));
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
    createAgentToken.mockRestore();
  }
});

test("Create token pressed while the list of projects is open shuts the list, sends once and holds the focus until the value takes it", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<CreatedAgentToken>();
  const createAgentToken = spyOn(api, "createAgentToken").mockReturnValue(answer.promise);
  const restore = renderSection();
  try {
    await screen.findByText("No agent tokens yet.");
    const dialog = await openNewToken(user);
    await writeLabel(user, "reviewer");
    await user.click(within(dialog).getByRole("button", { name: "Projects for private access" }));
    expect(await screen.findByRole("combobox", { name: "Search projects" })).toHaveFocus();

    await user.click(screen.getByRole("button", { name: "Create token" }));
    const sending = await screen.findByRole("button", { name: "Creating token…" });
    expect(screen.queryByRole("combobox", { name: "Search projects" })).toBeNull();
    expect(createAgentToken).toHaveBeenCalledTimes(1);
    expect(sending).toHaveFocus();

    await act(async () => answer.resolve({ ...token, name: "reviewer", token: MINTED }));
    const panel = await shownPanel(MINTED);
    expect(
      within(panel).getByText("Copy this token now. It will not be shown again.")
    ).toHaveFocus();
  } finally {
    restore();
    createAgentToken.mockRestore();
  }
});

test("an expiry choice of a new token keeps the focus while the token is made", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<CreatedAgentToken>();
  const createAgentToken = spyOn(api, "createAgentToken").mockReturnValue(answer.promise);
  const restore = renderSection();
  try {
    const dialog = await openNewToken(user);
    await writeLabel(user, "reviewer");
    const choice = within(dialog).getByRole<HTMLInputElement>("radio", { name: "90 days" });
    expect(choice).toBeChecked();
    await pressHeld(user, choice, {
      name: "90 days",
      sent: () => createAgentToken.mock.calls.length,
    });
    await user.keyboard("{ArrowRight}");
    expect(within(dialog).getByRole("radio", { checked: true })).toBe(choice);
    const other = within(dialog).getByRole("radio", { name: "366 days" });
    act(() => other.focus());
    await user.keyboard(" ");
    expect(within(dialog).getByRole("radio", { checked: true })).toBe(choice);
    expect(within(dialog).getByRole("button", { name: "Creating token…" })).toHaveAttribute(
      "aria-busy",
      "true"
    );
  } finally {
    await act(async () => answer.reject(new ApiError(403, { code: "FORBIDDEN", error: "no" })));
    restore();
    createAgentToken.mockRestore();
  }
});

const REFUSED = new ApiError(403, { code: "FORBIDDEN", error: "no" });

function invalidEvents(): { readonly end: () => void; readonly seen: EventTarget[] } {
  const seen: EventTarget[] = [];
  const see = ({ target }: Event) => {
    if (target !== null) seen.push(target);
  };
  document.addEventListener("invalid", see, true);
  return { end: () => document.removeEventListener("invalid", see, true), seen };
}

test("Retry of a refused creation stands only while the form shows what was sent, and Create token sends what it shows", async () => {
  const user = userEvent.setup();
  const createAgentToken = spyOn(api, "createAgentToken").mockRejectedValue(REFUSED);
  const restore = renderSection();
  try {
    const dialog = await openNewToken(user);
    await writeLabel(user, "dated");
    const create = within(dialog).getByRole("button", { name: "Create token" });
    const choose = (name: string) => user.click(within(dialog).getByRole("radio", { name }));
    const retry = () => within(dialog).queryByRole("button", { name: "Retry" });
    const sent = (call: number) => createAgentToken.mock.calls[call]?.[0];
    await user.click(create);
    await waitFor(() => expect(retry()).not.toBeNull());

    await choose("7 days");
    expect(retry(), "Retry over another expiry").toBeNull();
    expect(within(dialog).getByRole("alert")).toHaveTextContent("Couldn't create the agent token.");
    await choose("90 days");
    await user.click(within(dialog).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createAgentToken).toHaveBeenCalledTimes(2));
    expect(sent(1)).toEqual(sent(0));
    await waitFor(() => expect(retry()).not.toBeNull());

    await user.click(box("Approve and control credentials", "new token"));
    expect(retry(), "Retry over other scopes").toBeNull();
    await writeLabel(user, " again");
    await choose("A date…");
    expect(retry(), "Retry over an empty date").toBeNull();
    const picked = dateValue(new Date(Date.now() + 10 * DAY_MS));
    await user.type(within(dialog).getByLabelText("Expiry date"), picked);
    await user.click(create);
    await waitFor(() => expect(createAgentToken).toHaveBeenCalledTimes(3));
    expect(sent(2)).toMatchObject({ name: "dated again", scopes: ["person"] });
    expect(dateValue(new Date(sent(2)?.expires_at ?? ""))).toBe(picked);
  } finally {
    restore();
    createAgentToken.mockRestore();
  }
});

test("a New token form opened after a refused creation offers no Retry of values it does not show", async () => {
  const user = userEvent.setup();
  const createAgentToken = spyOn(api, "createAgentToken").mockRejectedValue(REFUSED);
  const restore = renderSection();
  try {
    const first = await openNewToken(user);
    await writeLabel(user, "first");
    await user.click(within(first).getByRole("button", { name: "Create token" }));
    await within(first).findByRole("button", { name: "Retry" });
    await user.click(within(first).getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("button", { name: "Retry" })).toBeVisible();

    const second = await openNewToken(user);
    expect(within(second).getByLabelText("Label")).toHaveValue("");
    expect(within(second).queryByRole("button", { name: "Retry" })).toBeNull();
  } finally {
    restore();
    createAgentToken.mockRestore();
  }
});

test("while a token is created, a press on Creating token… and Enter in a cleared Label ask for no name", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<CreatedAgentToken>();
  const createAgentToken = spyOn(api, "createAgentToken").mockReturnValue(answer.promise);
  const restore = renderSection();
  const asked = invalidEvents();
  try {
    const dialog = await openNewToken(user);
    const label = within(dialog).getByLabelText("Label");
    await user.click(within(dialog).getByRole("button", { name: "Create token" }));
    expect(asked.seen, "the browser asks for a name before the creation").toEqual([label]);
    asked.seen.length = 0;
    await writeLabel(user, "named");
    await user.click(within(dialog).getByRole("button", { name: "Create token" }));
    const creating = await within(dialog).findByRole("button", { name: "Creating token…" });

    await user.clear(label);
    await user.keyboard("{Enter}");
    expect(asked.seen.length, "requests after Enter").toBe(0);
    expect(label).toHaveFocus();
    await user.click(creating);
    expect(asked.seen.length, "requests after a press on the button").toBe(0);
    expect(createAgentToken).toHaveBeenCalledTimes(1);
  } finally {
    asked.end();
    await act(async () => answer.reject(REFUSED));
    restore();
    createAgentToken.mockRestore();
  }
});

test("an empty expiry date says why it takes none while a token is created, stays required, and a press on Creating token… asks for none", async () => {
  const user = userEvent.setup();
  const form = (minting: boolean) => (
    <NewTokenDialog
      callerPending={false}
      limited={false}
      minting={minting}
      offered={MINT_SCOPES}
      onCancel={() => {}}
      onLabelChange={() => {}}
      onMint={() => {}}
      projectError={false}
      projectKeys={[]}
      refusal={() => undefined}
    />
  );
  const drawn = render(form(false));
  const asked = invalidEvents();
  try {
    await writeLabel(user, "dated");
    await user.click(screen.getByRole("radio", { name: "A date…" }));
    const date = screen.getByLabelText("Expiry date");
    await user.click(screen.getByRole("button", { name: "Create token" }));
    expect(asked.seen, "the browser asks for a date before the creation").toEqual([date]);
    asked.seen.length = 0;

    drawn.rerender(form(true));
    expect(date).toHaveAttribute("aria-disabled", "true");
    expect(date).toHaveAccessibleDescription(
      "The date cannot change while the token is being created."
    );
    expect(date).toBeRequired();
    await user.click(screen.getByRole("button", { name: "Creating token…" }));
    expect(asked.seen.length, "requests while the token is created").toBe(0);
  } finally {
    asked.end();
    drawn.unmount();
  }
});

test("Enter in the Expiry date box of a new token keeps the focus in the box while the token is made", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<CreatedAgentToken>();
  const createAgentToken = spyOn(api, "createAgentToken").mockReturnValue(answer.promise);
  const restore = renderSection();
  try {
    const dialog = await openNewToken(user);
    await writeLabel(user, "dated");
    await user.click(within(dialog).getByRole("radio", { name: "A date…" }));
    const date = within(dialog).getByLabelText<HTMLInputElement>("Expiry date");
    const picked = dateValue(new Date(Date.now() + 10 * DAY_MS));
    await user.type(date, picked);
    await pressHeld(user, date, {
      name: "Expiry date",
      sent: () => createAgentToken.mock.calls.length,
    });
    expect(date).toHaveAttribute("aria-disabled", "true");
    expect(date.readOnly).toBe(false);
    expect(date).toHaveAccessibleDescription(
      /The date cannot change while the token is being created\.$/
    );
    await user.type(date, dateValue(new Date(Date.now() + 20 * DAY_MS)), {
      initialSelectionEnd: picked.length,
      initialSelectionStart: 0,
    });
    expect(date).toHaveValue(picked);
    expect(date).toHaveFocus();
    expect(within(dialog).getByRole("button", { name: "Creating token…" })).toHaveAttribute(
      "aria-busy",
      "true"
    );
  } finally {
    await act(async () => answer.reject(new ApiError(403, { code: "FORBIDDEN", error: "no" })));
    restore();
    createAgentToken.mockRestore();
  }
});

test("Save in a token's Edit dialog says it is busy while its change is sent", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<never>();
  const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes").mockReturnValue(answer.promise);
  const restore = renderSection([{ ...token, scopes: ["person"] }]);
  try {
    const dialog = await openEdit(user, "architect");
    await user.click(box("Approve and control credentials", "architect"));
    const save = within(dialog).getByRole("button", { name: "Save" });
    await user.click(save);
    await waitFor(() => expect(setAgentTokenScopes).toHaveBeenCalledTimes(1));
    expect(save).toHaveAccessibleName("Saving…");
    expect(save.getAttribute("aria-disabled")).toBe("true");
    expect(save).toHaveAttribute("aria-busy", "true");
  } finally {
    await act(async () => answer.reject(new ApiError(403, { code: "FORBIDDEN", error: "no" })));
    restore();
    setAgentTokenScopes.mockRestore();
  }
});

test("Save in a token's Edit dialog gives the focus back to the token's Edit once its write lands", async () => {
  const user = userEvent.setup();
  const personOnly: AgentToken = { ...token, scopes: ["person"] };
  const answer = Promise.withResolvers<AgentToken>();
  const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes").mockReturnValue(answer.promise);
  const restore = renderSection([personOnly]);
  try {
    const edit = await screen.findByRole("button", { name: "Edit architect" });
    const dialog = await openEdit(user, "architect");
    await user.click(box("Approve and control credentials", "architect"));
    act(() => within(dialog).getByRole("button", { name: "Save" }).focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(setAgentTokenScopes).toHaveBeenCalledTimes(1));
    await act(async () => answer.resolve({ ...personOnly, scopes: ["person", "approve"] }));
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    expect(scopeLabels("architect")).toEqual(["Act as you", "Approve"]);
    expect(document.activeElement).toBe(edit);
  } finally {
    restore();
    setAgentTokenScopes.mockRestore();
  }
});

test.each([
  {
    busy: () => ({ words: "Revoking it and minting another…" }),
    made: ["lost"],
    name: "Revoke it and mint another",
    named: () => "Revoke it and mint another",
  },
  {
    busy: (at: string) => ({
      name: `Revoking the one created ${at}`,
      words: "Revoking the one created…",
    }),
    made: ["first", "second"],
    name: "Revoke the one created",
    named: (at: string) => `Revoke the one created ${at}`,
  },
] as const)(
  "$name, held while its revoke is out, keeps the focus, a second press sends nothing, and it alone says so until the refusal",
  async ({ busy, made, name, named }) => {
    const listed = made.map((id, index) => madeAt(id, "reviewer", 60_000 * (index + 1)));
    const page = await mintLostWith(userEvent.setup(), [...listed, token], [true]);
    const revoked = Promise.withResolvers<never>();
    page.revokeAgentToken.mockReturnValue(revoked.promise);
    const [at = "", ...othersAt] = listed
      .map(({ created_at }) => new Date(created_at).toLocaleString())
      .reverse();

    try {
      const pressed = await screen.findByRole("button", { name: named(at) });
      await pressHeld(page.user, pressed, {
        busy: busy(at),
        name,
        sent: () => page.revokeAgentToken.mock.calls.length,
      });
      expect(pressed).toHaveAttribute("aria-busy", "true");
      expect(page.asked).toHaveLength(1);
      for (const other of othersAt) {
        expectWords(screen.getByRole("button", { name: named(other) }), {
          name: named(other),
          words: name,
        });
      }
      const inTheList = screen.getAllByRole("button", { name: "Revoke reviewer" });
      expect(inTheList.map(({ textContent }) => textContent)).toEqual(made.map(() => "Revoke"));

      await act(async () => revoked.reject(REFUSED));
      await waitFor(() => expect(pressed).not.toHaveAttribute("aria-disabled"));
      expectWords(pressed, { name: named(at), words: name });
    } finally {
      await act(async () => revoked.reject(REFUSED));
      page.restore();
    }
  }
);

test.each([
  { made: ["lost"], name: /^Revoke it and mint another$/ },
  { made: ["first", "second"], name: /^Revoke the one created/ },
] as const)(
  "the offer to replace a lost mint, $made.length made, says once why it is held while what the caller may do cannot be read, and Retry reads it again",
  async ({ made, name }) => {
    const listed = made.map((id, index) => madeAt(id, "reviewer", 60_000 * (index + 1)));
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const page = await mintLostWith(userEvent.setup(), [...listed, token], [true], [], client);
    const message = "Could not check which projects the new token needs.";
    const answerMe = (answer: () => Response) =>
      answerRequests(http.get("/api/v2/me", () => answer()));
    const stopFixup = emulateChromiumFocusFixup();
    try {
      const offers = await screen.findAllByRole("button", { name });
      expect(offers).toHaveLength(made.length);
      for (const offer of offers)
        await waitFor(() => expect(offer).not.toHaveAttribute("aria-disabled"));
      answerMe(() => Response.json({ code: "FORBIDDEN", error: "not you" }, { status: 403 }));
      await act(() => page.queryClient.refetchQueries({ queryKey: ["me"] }));
      const refusal = await screen.findByRole("alert");
      expect(refusal.querySelector("p")).toHaveTextContent(message);
      for (const offer of offers) {
        expect(offer).toHaveAccessibleDescription(message);
        expect(offer).toHaveAttribute("aria-disabled", "true");
        expect(offer).not.toHaveAttribute("aria-busy");
        await page.user.click(offer);
      }
      expect(page.asked).toHaveLength(0);

      answerMe(() => Response.json({ code: "FORBIDDEN", error: "no" }, { status: 403 }));
      await act(() => page.queryClient.refetchQueries({ queryKey: ["me"] }));
      await waitFor(() => expect(within(refusal).queryByRole("button")).toBeNull());
      expect(refusal.querySelector("p")).toHaveTextContent(message);
      answerMe(() => Response.json({ code: "INTERNAL", error: "not now" }, { status: 500 }));
      await act(() => page.queryClient.refetchQueries({ queryKey: ["me"] }));
      await within(refusal).findByRole("button", { name: "Retry" });

      answerMe(() => Response.json(meAnswer(["person", "approve"])));
      act(() => within(refusal).getByRole("button", { name: "Retry" }).focus());
      await page.user.keyboard("{Enter}");
      await waitFor(() => expect(refusal).not.toBeInTheDocument());
      for (const offer of offers) expect(offer).not.toHaveAttribute("aria-disabled");
      await afterFrameAndTasks();
      expect(screen.getByRole("button", { name: "Edit architect" })).toHaveFocus();
    } finally {
      stopFixup();
      page.restore();
    }
  }
);

test("a lost read-only mint is replaced by a read-only token", async () => {
  const lost: AgentToken = { ...madeAt("lost", "reviewer", 60_000), scopes: ["read", "person"] };
  const page = await mintLostWith(userEvent.setup(), [lost, token], [true], ["approve", "read"]);

  try {
    expect(page.createAgentToken.mock.calls[0]?.[0]).toEqual({
      expires_at: expect.any(String),
      name: "reviewer",
      scopes: ["person", "read"],
    });
    await page.user.click(
      await screen.findByRole("button", { name: "Revoke it and mint another" })
    );
    await waitFor(() => expect(page.revokeAgentToken).toHaveBeenCalledWith(lost.id, keyedAttempt));
    await waitFor(() => expect(page.createAgentToken).toHaveBeenCalledTimes(2));
    expect(page.createAgentToken.mock.calls[1]?.[0]).toEqual({
      expires_at: lost.expires_at,
      name: "reviewer",
      scopes: ["person", "read"],
    });
  } finally {
    page.restore();
  }
});

async function renderWithListReadOut(listed: AgentToken[]): Promise<{
  listAgentTokens: Mock<typeof api.listAgentTokens>;
  restore: () => void;
  staleRead: ReturnType<typeof Promise.withResolvers<AgentToken[]>>;
}> {
  const staleRead = Promise.withResolvers<AgentToken[]>();
  const listAgentTokens = spyOn(api, "listAgentTokens")
    .mockResolvedValueOnce(listed)
    .mockReturnValueOnce(staleRead.promise);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      <AgentTokensSection />
    </QueryClientProvider>
  );
  await screen.findByRole("cell", { name: "dsp_AbCdEf12" });
  await act(async () => {
    void queryClient.invalidateQueries({ queryKey: ["agent-tokens"] });
  });
  expect(listAgentTokens).toHaveBeenCalledTimes(2);
  return {
    listAgentTokens,
    restore: () => {
      cleanup();
      queryClient.clear();
      listAgentTokens.mockRestore();
    },
    staleRead,
  };
}

function listedPrefixes(): (string | null)[] {
  return screen.getAllByRole("cell", { name: /^dsp_/ }).map((cell) => cell.textContent);
}

test("a list read asked before a mint answered does not drop the token the mint made", async () => {
  const user = userEvent.setup();
  const page = await renderWithListReadOut([token]);
  const reviewer: AgentToken = {
    ...token,
    id: "22222222-2222-2222-2222-222222222222",
    name: "reviewer",
    prefix: "ZyXw9876",
  };
  const minted = Promise.withResolvers<CreatedAgentToken>();
  const createAgentToken = spyOn(api, "createAgentToken").mockReturnValue(minted.promise);

  try {
    await pressNewToken(user, "reviewer");
    await waitFor(() => expect(createAgentToken).toHaveBeenCalledTimes(1));
    page.listAgentTokens.mockResolvedValueOnce([reviewer, token]);
    await act(async () => {
      minted.resolve({ ...reviewer, token: "dsp_ZyXw9876abcdefghijklmnopqrstuvwxyz0123456789" });
    });
    await waitFor(() => expect(listedPrefixes()).toEqual(["dsp_ZyXw9876", "dsp_AbCdEf12"]));

    await act(async () => {
      page.staleRead.resolve([token]);
      await settle();
    });
    expect(listedPrefixes()).toEqual(["dsp_ZyXw9876", "dsp_AbCdEf12"]);
    expect(page.listAgentTokens).toHaveBeenCalledTimes(3);
  } finally {
    page.restore();
    createAgentToken.mockRestore();
  }
});

test("a list read asked before a revoke answered does not show the revoked token live again", async () => {
  const user = userEvent.setup();
  const page = await renderWithListReadOut([token]);
  const revoked = Promise.withResolvers<void>();
  const revokeAgentToken = spyOn(api, "revokeAgentToken").mockReturnValue(revoked.promise);
  const originalConfirm = window.confirm;
  window.confirm = () => true;

  try {
    await user.click(screen.getByRole("button", { name: "Revoke architect" }));
    await waitFor(() => expect(revokeAgentToken).toHaveBeenCalledWith(token.id, keyedAttempt));
    page.listAgentTokens.mockResolvedValueOnce([{ ...token, revoked_at: "2026-09-13T00:00:00Z" }]);
    await act(async () => {
      revoked.resolve();
    });
    await user.click(await screen.findByRole("button", { name: "Ended tokens (1)" }));
    await waitFor(() => expect(screen.queryByText("Revoked")).not.toBeNull());

    await act(async () => {
      page.staleRead.resolve([token]);
      await settle();
    });
    expect(screen.queryByText("Revoked")).not.toBeNull();
    expect(screen.queryByRole("button", { name: "Revoke architect" })).toBeNull();
    expect(page.listAgentTokens).toHaveBeenCalledTimes(3);
  } finally {
    window.confirm = originalConfirm;
    page.restore();
    revokeAgentToken.mockRestore();
  }
});

test("a revoke pressed on a list read before an administrator's revoke shows the administrator and that first time", async () => {
  const user = userEvent.setup();
  const pressedOn = new Date(2026, 11, 2, 12);
  setSystemTime(pressedOn);
  answerWhoami({ scopes: ["person", "approve"] });
  const reread = Promise.withResolvers<AgentToken[]>();
  const listAgentTokens = spyOn(api, "listAgentTokens")
    .mockResolvedValueOnce([token])
    .mockReturnValueOnce(reread.promise);
  const revokeAgentToken = spyOn(api, "revokeAgentToken").mockResolvedValue();
  const originalConfirm = window.confirm;
  window.confirm = () => true;
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

  try {
    render(
      <QueryClientProvider client={queryClient}>
        <AgentTokensSection />
      </QueryClientProvider>
    );
    await user.click(await screen.findByRole("button", { name: "Revoke architect" }));
    await user.click(await screen.findByRole("button", { name: "Ended tokens (1)" }));
    expect(revokeAgentToken).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("button", { name: "Revoke architect" })).toBeNull();
    const revoked = () => {
      const cell = screen.getByText("architect").closest("tr")?.lastElementChild;
      return [cell?.textContent, cell?.querySelector("[title]")?.getAttribute("title")];
    };
    expect(revoked()).toEqual([
      `Revoked ${dayMonthYear.format(pressedOn)}`,
      `Revoked ${pressedOn.toLocaleString()}`,
    ]);

    reread.resolve([
      { ...token, revoked_at: REVOKED_AT.toISOString(), revoked_by: "admin@example.com" },
    ]);
    await waitFor(() =>
      expect(revoked()).toEqual([
        `Revoked ${dayMonthYear.format(REVOKED_AT)} by admin@example.com`,
        `Revoked ${REVOKED_AT.toLocaleString()} by admin@example.com`,
      ])
    );
    expect(listAgentTokens).toHaveBeenCalledTimes(2);
  } finally {
    cleanup();
    queryClient.clear();
    window.confirm = originalConfirm;
    listAgentTokens.mockRestore();
    revokeAgentToken.mockRestore();
  }
});

async function revokeAnswered(
  listed: () => AgentToken[],
  answer: (key: string, request: number) => Response
) {
  jest.useFakeTimers();
  const keys: string[] = [];
  answerRequests(
    http.get("/api/v2/me/agent-tokens", () => {
      const items = listed();
      return Response.json({ items, limit: 200, offset: 0, total: items.length });
    }),
    http.delete(`/api/v2/tokens/${token.id}`, ({ request }) => {
      const key = request.headers.get("Idempotency-Key") ?? "";
      keys.push(key);
      return answer(key, keys.length);
    })
  );
  const originalConfirm = window.confirm;
  window.confirm = () => true;
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      <AgentTokensSection />
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  await userOnFakeClock().click(
    await screen.findByRole("button", { name: `Revoke ${token.name}` })
  );
  await tick(12_000);
  return {
    keys,
    restore: () => {
      realClock();
      cleanup();
      queryClient.clear();
      window.confirm = originalConfirm;
    },
  };
}

test("a revoke whose first answer is lost and whose repeat finds no such token is not confirmed, and the token stays listed", async () => {
  const missing = `you can revoke no agent token ${token.id} here`;
  const page = await revokeAnswered(
    () => [token],
    (_key, request) =>
      request === 1
        ? Response.error()
        : Response.json(
            {
              code: "AGENT_TOKEN_NOT_FOUND",
              detail: missing,
              error: missing,
              status: 404,
              title: "Not Found",
              type: "about:blank",
            },
            {
              headers: { "Content-Type": "application/problem+json" },
              status: 404,
            }
          )
  );
  try {
    expect(
      await screen.findByText(
        `Not confirmed: Agent token ${token.id} revoked — it may have been saved. Dispatch's last answer: "${missing}".`,
        { exact: false }
      )
    ).toBeVisible();
    expect(page.keys).toEqual([expect.stringMatching(/./), page.keys[0] ?? ""]);
    expect(screen.getByRole("button", { name: `Revoke ${token.name}` })).toBeVisible();
    expect(screen.queryByRole("button", { name: "Ended tokens (1)" })).toBeNull();
  } finally {
    page.restore();
  }
});

test("a revoke whose first answer is lost ends the token once its repeat gets the answer kept under its key", async () => {
  let revoked = false;
  const page = await revokeAnswered(
    () => [{ ...token, revoked_at: revoked ? "2026-09-13T00:00:00Z" : null }],
    (key, request) => {
      if (request === 1) return Response.error();
      revoked = true;
      return new Response(null, {
        headers: { "Idempotency-Key": key, "Idempotency-Replayed": "?1" },
        status: 204,
      });
    }
  );
  try {
    expect(await screen.findByRole("button", { name: "Ended tokens (1)" })).toBeVisible();
    expect(page.keys).toEqual([expect.stringMatching(/./), page.keys[0] ?? ""]);
    expect(screen.queryByRole("button", { name: `Revoke ${token.name}` })).toBeNull();
    expect(screen.queryByRole("region", { name: "Pending changes" })).toBeNull();
  } finally {
    page.restore();
  }
});
test("a revoke that reaches a server of the release before is sent four times, then says that a release is in progress, and the token stays live", async () => {
  const noRoute = `no route for DELETE /api/v2/tokens/${token.id}`;
  const page = await revokeAnswered(
    () => [token],
    () =>
      Response.json(
        {
          code: "NO_ROUTE",
          detail: noRoute,
          error: noRoute,
          hint: "GET /api/v2 lists every route",
          status: 404,
          title: "Not Found",
          type: "about:blank",
        },
        { headers: { "Content-Type": "application/problem+json" }, status: 404 }
      )
  );
  try {
    expect(
      await screen.findByText(
        `Not saved: Agent token ${token.id} revoked — ${NO_ROUTE_ROLLING_RELEASE_MESSAGE}`
      )
    ).toBeVisible();
    expect(page.keys).toEqual(Array(4).fill(expect.stringMatching(/./)));
    expect(new Set(page.keys).size).toBe(1);
    expect(screen.getByRole("button", { name: `Revoke ${token.name}` })).toBeVisible();
    expect(screen.queryByRole("button", { name: "Ended tokens (1)" })).toBeNull();
  } finally {
    page.restore();
  }
});

test("a list read asked before a scope change answered does not put back the scopes it replaced", async () => {
  const user = userEvent.setup();
  const personOnly: AgentToken = { ...token, scopes: ["person"] };
  const both: AgentToken = { ...personOnly, scopes: ["person", "approve"] };
  const page = await renderWithListReadOut([personOnly]);
  const changed = Promise.withResolvers<AgentToken>();
  const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes").mockReturnValue(changed.promise);

  try {
    await openEdit(user, "architect");
    await user.click(box("Approve and control credentials", "architect"));
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(setAgentTokenScopes).toHaveBeenCalledWith(
        personOnly.id,
        ["person", "approve"],
        keyedAttempt
      )
    );
    page.listAgentTokens.mockResolvedValueOnce([both]);
    await act(async () => {
      changed.resolve(both);
    });
    await waitFor(() => expect(scopeLabels("architect")).toEqual(["Act as you", "Approve"]));

    await act(async () => {
      page.staleRead.resolve([personOnly]);
      await settle();
    });
    expect(scopeLabels("architect")).toEqual(["Act as you", "Approve"]);
    expect(page.listAgentTokens).toHaveBeenCalledTimes(3);
  } finally {
    page.restore();
    setAgentTokenScopes.mockRestore();
  }
});

test("Save keeps the focus, and the page, when the read after it gets no answer", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const personOnly: AgentToken = { ...token, scopes: ["person"] };
  const both: AgentToken = { ...personOnly, scopes: ["person", "approve"] };
  const page = await renderWithListReadOut([personOnly]);
  const answer = Promise.withResolvers<AgentToken>();
  const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes").mockReturnValue(answer.promise);
  page.listAgentTokens.mockRejectedValue(noAnswer());

  try {
    const edit = screen.getByRole("button", { name: "Edit architect" });
    const dialog = await openEdit(user, "architect");
    await user.click(box("Approve and control credentials", "architect"));
    const save = within(dialog).getByRole("button", { name: "Save" });
    act(() => save.focus());
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(setAgentTokenScopes).toHaveBeenCalledWith(
        personOnly.id,
        ["person", "approve"],
        keyedAttempt
      )
    );
    await act(async () => answer.resolve(both));
    await screen.findByText("Could not refresh the agent tokens. Showing what was last loaded.");
    expect(dialog).not.toBeInTheDocument();
    expect(scopeLabels("architect")).toEqual(["Act as you", "Approve"]);
    await afterFrameAndTasks();
    expectKept("the agent tokens", edit, "Edit architect");
  } finally {
    page.restore();
    stopFocusFixup();
    setAgentTokenScopes.mockRestore();
  }
});

test("a token's Edit dialog closes when Dispatch refuses the tokens, and stays closed once they load again", async () => {
  const user = userEvent.setup();
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([token]);
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const readTokens = () => act(() => queryClient.invalidateQueries({ queryKey: ["agent-tokens"] }));
  render(
    <QueryClientProvider client={queryClient}>
      <AgentTokensSection />
    </QueryClientProvider>
  );
  try {
    const dialog = await openEdit(user, "architect");
    listAgentTokens.mockRejectedValue(noAnswer());
    await readTokens();
    expect(dialog).toBeInTheDocument();

    listAgentTokens.mockRejectedValue(refusal());
    await readTokens();
    expect(dialog).not.toBeInTheDocument();
    expect(screen.getByText("Couldn't load agent tokens.")).toBeInTheDocument();

    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    listAgentTokens.mockResolvedValue([token]);
    await readTokens();
    await screen.findByRole("button", { name: "Edit architect" });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  } finally {
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
  }
});

async function heldAnswer<T>(answer: () => T): Promise<T> {
  await frameAndTasks();
  await frameAndTasks();
  return answer();
}

const savedBefore = () =>
  heldAnswer<never>(() => {
    throw new ApiError(409, { code: "KEY_COMMITTED", error: "already made" });
  });
const NEW_VALUE = "Copy this token now. It will not be shown again.";

interface TokensPage {
  readonly client: DispatchQueryClient;
  readonly create: Mock<typeof api.createAgentToken>;
  readonly list: Mock<typeof api.listAgentTokens>;
  readonly restore: () => void;
  readonly revoke: Mock<typeof api.revokeAgentToken>;
  readonly setScopes: Mock<typeof api.setAgentTokenScopes>;
}

async function renderBeforeRefusal(): Promise<TokensPage> {
  const personOnly: AgentToken = { ...token, scopes: ["person"] };
  const list = spyOn(api, "listAgentTokens").mockResolvedValue([personOnly]);
  const create = spyOn(api, "createAgentToken").mockImplementation(() =>
    heldAnswer(() => ({
      ...token,
      id: "22222222-2222-2222-2222-222222222222",
      name: "reviewer",
      token: MINTED,
    }))
  );
  const setScopes = spyOn(api, "setAgentTokenScopes").mockImplementation(() =>
    heldAnswer(() => ({ ...personOnly, scopes: ["person", "approve"] }))
  );
  const revoke = spyOn(api, "revokeAgentToken").mockImplementation(() =>
    heldAnswer(() => undefined)
  );
  const confirm = spyOn(window, "confirm").mockReturnValue(true);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const stopFocusFixup = emulateChromiumFocusFixup();
  render(
    <QueryClientProvider client={client}>
      <main>
        <AgentTokensSection />
      </main>
    </QueryClientProvider>
  );
  await screen.findByRole("cell", { name: "dsp_AbCdEf12" });
  return {
    client,
    create,
    list,
    restore: () => {
      cleanup();
      client.clear();
      stopFocusFixup();
      for (const spy of [list, create, setScopes, revoke, confirm]) spy.mockRestore();
    },
    revoke,
    setScopes,
  };
}

async function holdListRead(
  list: Mock<typeof api.listAgentTokens>,
  client: QueryClient,
  earlier: boolean
): Promise<{ readonly refuse: (status: number) => Promise<void>; readonly reads: number }> {
  const read = Promise.withResolvers<AgentToken[]>();
  list.mockReturnValue(read.promise);
  if (earlier) {
    await act(async () => {
      void client.invalidateQueries({ queryKey: ["agent-tokens"] });
    });
  }
  return {
    reads: list.mock.calls.length,
    refuse: async (status) => {
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      await act(async () => read.reject(new ApiError(status, { error: "not yours" })));
      await screen.findByText("Couldn't load agent tokens.");
      await afterFrameAndTasks();
    },
  };
}

async function editByKey(user: UserEvent): Promise<HTMLElement> {
  act(() => screen.getByRole("button", { name: "Edit architect" }).focus());
  await user.keyboard("{Enter}");
  const dialog = await screen.findByRole("dialog", { name: "Edit architect" });
  act(() => box("Approve and control credentials", "architect").focus());
  await user.keyboard(" ");
  return dialog;
}

type ReachPress = (user: UserEvent, page: TokensPage) => Promise<HTMLElement>;

const LIST_PRESSES: readonly (readonly [string, number, boolean, ReachPress])[] = [
  [
    "Save in the Edit dialog, while an earlier read is out,",
    403,
    true,
    async (user) => within(await editByKey(user)).getByRole("button", { name: "Save" }),
  ],
  [
    "Save in the Edit dialog, saved before,",
    404,
    false,
    async (user, { setScopes }) => {
      setScopes.mockImplementation(savedBefore);
      return within(await editByKey(user)).getByRole("button", { name: "Save" });
    },
  ],
  [
    "Enter in a scope box of the Edit dialog",
    404,
    true,
    async (user) => {
      await editByKey(user);
      return box("Approve and control credentials", "architect");
    },
  ],
  [
    "Retry of a refused scope change",
    403,
    true,
    async (user, { setScopes }) => {
      setScopes.mockRejectedValueOnce(refusal());
      const dialog = await editByKey(user);
      act(() => within(dialog).getByRole("button", { name: "Save" }).focus());
      await user.keyboard("{Enter}");
      return within(dialog).findByRole("button", { name: "Retry" });
    },
  ],
  [
    "Revoke, while an earlier read is out,",
    404,
    true,
    async () => screen.getByRole("button", { name: "Revoke architect" }),
  ],
  [
    "Revoke, saved before,",
    403,
    false,
    async (_user, { revoke }) => {
      revoke.mockImplementation(savedBefore);
      return screen.getByRole("button", { name: "Revoke architect" });
    },
  ],
];

test.each(LIST_PRESSES)(
  "%s hands the focus to the error's place when Dispatch answers the read after it with %i",
  async (_press, status, earlier, reach) => {
    const user = userEvent.setup();
    const page = await renderBeforeRefusal();
    try {
      const pressed = await reach(user, page);
      await afterFrameAndTasks();
      const { reads, refuse } = await holdListRead(page.list, page.client, earlier);
      act(() => pressed.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(page.list.mock.calls.length).toBeGreaterThan(reads));
      await refuse(status);
      expectReplaced("Couldn't load agent tokens.");
    } finally {
      page.restore();
    }
  }
);

const MINT_PRESSES: readonly (readonly [string, string, number, ReachPress])[] = [
  [
    "Create token",
    NEW_VALUE,
    403,
    async () => screen.getByRole("button", { name: "Create token" }),
  ],
  ["Enter in the new token's Label", NEW_VALUE, 404, async () => screen.getByLabelText("Label")],
  [
    "Create token, saved before,",
    "New token",
    404,
    async (_user, { create }) => {
      create.mockImplementation(savedBefore);
      return screen.getByRole("button", { name: "Create token" });
    },
  ],
];

test.each(MINT_PRESSES)(
  "%s leaves the focus on “%s” when Dispatch answers the read after it with %i",
  async (_press, landing, status, reach) => {
    const user = userEvent.setup();
    const page = await renderBeforeRefusal();
    try {
      act(() => screen.getByRole("button", { name: "New token" }).focus());
      await user.keyboard("{Enter}");
      await screen.findByRole("dialog", { name: "New token" });
      await writeLabel(user, "reviewer");
      const pressed = await reach(user, page);
      await waitFor(() =>
        expect(screen.getByRole("button", { name: "Create token" })).not.toHaveAttribute(
          "aria-disabled"
        )
      );
      const { reads, refuse } = await holdListRead(page.list, page.client, landing === NEW_VALUE);
      act(() => pressed.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(page.list).toHaveBeenCalledTimes(reads + 1));
      await refuse(status);
      expect(focusedName(screen.getByText(landing), landing)).toBe(landing);
    } finally {
      page.restore();
    }
  }
);

test.each([
  ["Revoke it and mint another", ["lost"], 403],
  ["Revoke the one created", ["first", "second"], 404],
] as const)(
  "%s, answered with nothing for %j, hands the focus to the error's place when Dispatch answers the read after it with %i",
  async (name, made, status) => {
    const listed = made.map((id, index) => madeAt(id, "reviewer", 60_000 * (index + 1)));
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const stopFocusFixup = emulateChromiumFocusFixup();
    const page = await mintLostWith(userEvent.setup(), [...listed, token], [true], [], client);
    page.revokeAgentToken.mockImplementation(() => heldAnswer(() => undefined));
    page.createAgentToken.mockImplementation(savedBefore);
    try {
      const [pressed] = await screen.findAllByRole("button", { name: new RegExp(`^${name}`) });
      if (pressed === undefined) throw new Error(`The section drew no ${name}`);
      await afterFrameAndTasks();
      const { reads, refuse } = await holdListRead(page.listAgentTokens, client, false);
      act(() => pressed.focus());
      await page.user.keyboard("{Enter}");
      await waitFor(() => expect(page.listAgentTokens).toHaveBeenCalledTimes(reads + 1));
      expect(page.createAgentToken).toHaveBeenCalledTimes(2);
      await refuse(status);
      expectReplaced("Couldn't load agent tokens.");
    } finally {
      page.restore();
      stopFocusFixup();
    }
  }
);

test.each([
  ["Revoke it and mint another", ["lost"], 404],
  ["Revoke the one created", ["first", "second"], 403],
] as const)(
  "%s, answered with a value for %j, leaves the focus on the value's first line when Dispatch answers the read after it with %i",
  async (name, made, status) => {
    const listed = made.map((id, index) => madeAt(id, "reviewer", 60_000 * (index + 1)));
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const stopFocusFixup = emulateChromiumFocusFixup();
    const page = await mintLostWith(userEvent.setup(), [...listed, token], [true], [], client);
    page.revokeAgentToken.mockImplementation(() => heldAnswer(() => undefined));
    page.createAgentToken.mockImplementation(() =>
      heldAnswer(() => ({ ...token, id: "replacement", name: "reviewer", token: MINTED }))
    );
    try {
      const [pressed] = await screen.findAllByRole("button", { name: new RegExp(`^${name}`) });
      if (pressed === undefined) throw new Error(`The section drew no ${name}`);
      await afterFrameAndTasks();
      const { reads, refuse } = await holdListRead(page.listAgentTokens, client, true);
      act(() => pressed.focus());
      await page.user.keyboard("{Enter}");
      const value = await screen.findByText(NEW_VALUE);
      expect(page.listAgentTokens.mock.calls.length).toBeGreaterThan(reads);
      await refuse(status);
      expect(focusedName(value, NEW_VALUE)).toBe(NEW_VALUE);
    } finally {
      page.restore();
      stopFocusFixup();
    }
  }
);

test("a mint the reader stopped says Retry asks again under its key, until the form shows something else", async () => {
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([]);
  const createAgentToken = spyOn(api, "createAgentToken").mockRejectedValue(
    new NetworkError("/api/v2/me/agent-tokens", new TypeError("Failed to fetch"))
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={queryClient}>
        <AgentTokensSection />
      </QueryClientProvider>
    );
    await openNewToken(userEvent.setup());
    await waitFor(() => {
      expect(queryClient.isFetching()).toBe(0);
      expect(screen.getByRole("button", { name: "Create token" })).not.toHaveAttribute(
        "aria-disabled"
      );
    });
    jest.useFakeTimers();
    const user = userOnFakeClock();
    await pressNewToken(user, "reviewer");
    await stopTheLateWrite(queryClient);
    const dialog = screen.getByRole("dialog", { name: "New token" });
    expect(within(dialog).getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the new agent token", "made", {
        method: "POST",
        stopped: new SendStoppedError(),
      })
    );
    expect(within(dialog).getByRole("button", { name: "Retry" })).toBeVisible();

    await writeLabel(user, " two");
    expect(within(dialog).queryByRole("button", { name: "Retry" })).toBeNull();
    expect(within(dialog).getByRole("alert")).toHaveTextContent(
      "Dispatch has not confirmed the new agent token: it may have been made. Create token sends what the form shows now."
    );
  } finally {
    realClock();
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
    createAgentToken.mockRestore();
  }
});
