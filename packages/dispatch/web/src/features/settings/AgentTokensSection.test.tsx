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
import type { CredentialCapabilities } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the submit site below is a form submitted with no control pressed, which user-event has no form for
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { stubFailedCopy } from "../../__tests__/clipboard";
import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { pressHeld } from "../../__tests__/held-press";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { TABLE_SHELL } from "../../__tests__/table-shell";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import type { AgentToken, CreatedAgentToken, DispatchTokenScope } from "../../api/types";
import { SCROLLER_LABELS } from "../../components/scroller-labels";
import { inlineWarningText } from "../../theme/classes";
import { textMutedOnSurface } from "../../theme/shell-classes";
import { overflowing } from "../issue-page/words-scroll-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { AgentTokensSection } from "./AgentTokensSection";

type WritingTokenScope = Exclude<DispatchTokenScope, "read">;

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** What the credential capabilities say, which the section reads to decide whether to draw its
 *  Dispatch sign-in guidance (`useDispatchSignIn`): no sign-in served unless a row says so. */
let capabilities: Mock<typeof api.getCredentialCapabilities>;

/**
 * What the token list reads off the page to draw the table or the cards, which happy-dom lays out
 * none of (`getBoundingClientRect`): `column`, the width of the list's own box, as wide as the
 * section; and `need`, the width of the copy of the table it draws to measure it (`TableNeed`).
 * A row sets them before the list reads them: as the list is drawn, as a new token list is drawn,
 * or as a row resizes the box. The table fits unless a row says otherwise.
 */
const widths = { column: 1072, need: 986 };

/** The copy of the table, with the box it stands in, as it stood when the list last read it: the
 *  list draws it only until then, so a row reads its rows here. */
let lastCopy: Element | undefined;

const drawnRect = Element.prototype.getBoundingClientRect;

let listRect: Mock<Element["getBoundingClientRect"]>;

beforeEach(() => {
  capabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
  widths.column = 1072;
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
    return drawnRect.call(this);
  });
});
// The rows that pin the clock (`setSystemTime`) restore none themselves: this hook gives the real
// clock back after every row, a row the command's guard ends among them.
afterEach(() => {
  capabilities.mockRestore();
  listRect.mockRestore();
  setSystemTime();
});

/** Tailwind's own rules for the classes that draw one form of a card's days left
 *  (`DAYS_LEFT_FORM`): `hidden`, and the container's variants as they apply in a card 22.25rem
 *  wide or more. happy-dom applies a stylesheet it is given but loads none of the app's generated
 *  CSS and evaluates no container query (`components/ControlRow.test.tsx` reads its row's rules
 *  the same way), so a row puts in the rules a card of its width takes. */
const HIDDEN_CSS = ".hidden{display:none}";
const ROOMY_CARD_CSS = String.raw`.\@min-\[22\.25rem\]\/token-cards\:inline{display:inline}.\@min-\[22\.25rem\]\/token-cards\:hidden{display:none}`;

/** Puts in the rules a card takes at its width, `roomy` for 22.25rem or more. Answers their
 *  removal. */
function cardRules(roomy: boolean): () => void {
  const sheet = document.createElement("style");
  sheet.textContent = roomy ? HIDDEN_CSS + ROOMY_CARD_CSS : HIDDEN_CSS;
  document.head.append(sheet);
  return () => sheet.remove();
}

/** The words `element` draws: its text, less each run under an element the page's rules take
 *  out (`display: none`). */
function drawnText(element: Element): string {
  let text = "";
  const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    let shown = true;
    for (let box = node.parentElement; box !== null && shown; box = box.parentElement) {
      shown = getComputedStyle(box).display !== "none";
      if (box === element) break;
    }
    if (shown) text += node.textContent ?? "";
  }
  return text;
}

const DAY_MS = 24 * 60 * 60 * 1000;

const token: AgentToken = {
  created_at: "2026-09-12T00:00:00Z",
  // Far from its expiry whenever the file runs, so the token is live and its date plain.
  expires_at: new Date(Date.now() + 90 * DAY_MS).toISOString(),
  id: "11111111-1111-1111-1111-111111111111",
  last_used_at: null,
  name: "architect",
  prefix: "AbCdEf12",
  projects: [],
  revoked_at: null,
  scopes: ["person", "approve"],
};

/** The Settings token section listing `listed`, none unless given. */
function renderSection(listed: AgentToken[] = []): () => void {
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue(listed);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      <AgentTokensSection />
    </QueryClientProvider>
  );
  return () => {
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
  };
}

/** Presses the section's New token and answers the dialog it opens. */
async function openNewToken(user: UserEvent): Promise<HTMLElement> {
  await user.click(screen.getByRole("button", { name: "New token" }));
  return screen.findByRole("dialog", { name: "New token" });
}

/** Presses the Edit of the token labelled `name` and answers the dialog it opens. */
async function openEdit(user: UserEvent, name: string): Promise<HTMLElement> {
  await user.click(await screen.findByRole("button", { name: `Edit ${name}` }));
  return screen.findByRole("dialog", { name: `Edit ${name}` });
}

/** Writes `label` in the open New token dialog. */
async function writeLabel(user: UserEvent, label: string): Promise<void> {
  await user.click(screen.getByLabelText("Label"));
  await user.paste(label);
}

/** The short scope labels the list shows for the token labelled `name`. */
function scopeLabels(name: string): (string | null)[] {
  return within(screen.getByRole("list", { name: `Scopes of ${name}` }))
    .getAllByRole("listitem")
    .map((item) => item.textContent);
}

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
    // The mint closed its dialog: the value is shown once, in the section.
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

    await user.click(screen.getByRole("button", { name: "Revoke architect" }));
    await waitFor(() => expect(revokeAgentToken).toHaveBeenCalledWith(token.id, keyedAttempt));
    // The revoked token stands under the ended tokens, which the list shows closed.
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

// The guidance sends a session or tool to a Dispatch sign-in only where the deployment serves one:
// its page to type the code in (`machine_code_page`) and its broker taking sign-ins
// (`dispatch_sign_in`). Where either is missing, an older Dispatch's answer that carries no
// `dispatch_sign_in` among them, the block is not drawn and the token list stands alone. Its
// Machine login link keeps the line box of its sentence (`dispatch-inline-link`), so the 44 px
// floor every other link takes below 1280 px does not break the sentence there.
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
      // An older Dispatch's answer carries no `dispatch_sign_in`, which this build's type requires.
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

/** The two lists a row draws, by the width the table of its tokens needs against the 1,072 px
 *  column (`widths`): the table, and the cards. Each names the list by its role. */
const LISTS = [
  ["table", 986],
  ["list", 1100],
] as const;

/** Whether `first` stands before `second` in the page. */
function before(first: Node, second: Node): boolean {
  return (first.compareDocumentPosition(second) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
}

/** The panel that shows a new token's value once, found by that value. */
async function shownPanel(value: string): Promise<HTMLElement> {
  const panel = (await screen.findByText(value)).closest<HTMLElement>('[role="status"]');
  if (panel === null) throw new Error(`${value} stands in no status panel`);
  return panel;
}

// A made token's value is shown once, so its panel stands at the top of the section, under New
// token and above the token list, at the table's width and as cards: at the section's end, below
// the list and the sign-in help, it would stand out of view once the dialog closed with a few
// tokens listed.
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

// The panel's first line takes the focus once the New token dialog closes, so the page shows the
// value wherever the reader had scrolled: the dialog gives the focus back to New token as it
// closes, and that focus alone would scroll the page back to New token, away from the value.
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

/** The list of tokens as the page draws it: the table, or the cards of the live tokens, or null
 *  where neither is drawn. */
function drawnList(): "table" | "cards" | null {
  if (screen.queryByRole("table", { name: "Agent tokens" }) !== null) return "table";
  return screen.queryByRole("list", { name: "Agent tokens" }) === null ? null : "cards";
}

// The table stands where the column holds the table that the listed tokens need, and a card for
// each token stands where it does not: at one column, the list whose table fits draws the table,
// and the list whose table is wider draws the cards.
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

// The layout follows the column's width and the token list, and nothing else: a token whose
// table the column cannot hold turns the list to cards as it is listed, a wider column turns it
// back to the table, and a resize that leaves the width as it was moves nothing.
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

// The list measures the table it would draw from a copy, drawn in the commit that brings a new
// token list and gone in the next: a row for every token, live and ended, whatever the ended
// toggle shows, with each name cut to its first 40 characters, and nothing in it a reader can
// reach.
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
      ["revoked", "Revoked"],
    ]);
    for (const button of lastCopy.querySelectorAll("button")) {
      expect(button.hasAttribute("disabled"), button.textContent ?? "").toBe(true);
    }
    // The copy is gone once it has been read.
    expect(document.querySelector("[data-token-table-need]")).toBeNull();
  } finally {
    restore();
  }
});

// No layout is drawn before the list knows which one fits: the first list the page draws, in
// the first commit that draws one, is already the one whose table fits or the cards.
test("the first list drawn is already the one that fits the column", async () => {
  for (const [list, need] of [
    ["table", 986],
    ["cards", 1100],
  ] as const) {
    widths.need = need;
    // Each list element added to the page, read once the commits are made: an element found
    // under two added nodes - the list's box, and the list drawn into it - is one list.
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
              // The copy that measures the table (`aria-hidden`) is no list a reader sees.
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

// A card writes the days left in full ("in 6 days") where it has the room for them, and in the
// narrow words the ages take ("in 6d") where it does not, by its own width: the cards' box is
// their container, and from 22.25rem a card draws the long form.
test("a card writes the days left in full from 22.25rem of its own width, and in the narrow words below it", async () => {
  const now = new Date(2026, 11, 2, 12, 0, 0);
  setSystemTime(now);
  widths.need = 1100;
  const restore = renderSection([
    tokenNamed("six-days", { expires_at: new Date(2026, 11, 8, 12).toISOString() }),
    tokenNamed("tomorrow", { expires_at: new Date(2026, 11, 3, 12).toISOString() }),
  ]);
  try {
    const cards = await screen.findByRole("list", { name: "Agent tokens" });
    expect(cards.closest(".\\@container\\/token-cards")).not.toBeNull();
    const [six, tomorrow] = Array.from(
      cards.children,
      (card) => card.lastElementChild as HTMLElement
    );
    if (six === undefined || tomorrow === undefined) throw new Error("the cards are not drawn");
    for (const [roomy, sixWords] of [
      [true, "in 6 days"],
      [false, "in 6d"],
    ] as const) {
      const removeRules = cardRules(roomy);
      try {
        const width = roomy ? "a card of 22.25rem" : "a narrower card";
        expect(drawnText(six), width).toBe(`Created 3mo ago · Used never · Expires ${sixWords}`);
        // "tomorrow" is the same word in both forms, drawn once.
        expect(drawnText(tomorrow), width).toBe("Created 3mo ago · Used never · Expires tomorrow");
      } finally {
        removeRules();
      }
    }
    expect(within(six).getByText("in 6 days").closest("time")?.className).toBe(inlineWarningText);
  } finally {
    restore();
  }
});

// After Create token the focus is on the value's panel, and the keyboard alone copies the value:
// one Tab reaches Copy token, and Enter presses it.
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

/** The box labelled `label` for `subject`, as a checkbox the test can read and click. */
function box(label: string, subject: string): HTMLInputElement {
  return screen.getByRole("checkbox", { name: `${label} (${subject})` }) as HTMLInputElement;
}

// A token's two scopes are what it may do: act as its person, and settle what its person
// settles. The list shows the set the token holds as labels, and its Edit dialog its boxes, which
// start from that set; Save writes back the whole set, since the PATCH replaces it rather than
// adding to it. No token holds Approve without Act as you, so each box carries the other where the
// server would refuse the pair. A token that writes is offered no Read only box, and no PATCH
// sends `read`: no token that writes becomes read only.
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
    // The list draws no box: the boxes are the dialog's.
    expect(screen.queryByRole("checkbox")).toBeNull();

    await openEdit(user, "architect");
    expect(box("Act as you", "architect").checked).toBe(true);
    expect(box("Approve and control credentials", "architect").checked).toBe(false);

    await user.click(box("Approve and control credentials", "architect"));
    expect(box("Approve and control credentials", "architect").checked).toBe(true);
    // A box writes nothing until Save.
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
    expect(box("Approve and control credentials", "architect").checked).toBe(true);
    expect(screen.queryByRole("checkbox", { name: "Read only (architect)" })).toBeNull();
    await user.click(box("Act as you", "architect"));
    expect(box("Approve and control credentials", "architect").checked).toBe(false);
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(setAgentTokenScopes).toHaveBeenLastCalledWith(personOnly.id, [], keyedAttempt)
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(screen.getByText("No scope")).toBeDefined();
    for (const call of setAgentTokenScopes.mock.calls) expect(call[1]).not.toContain("read");

    // A Save that changes nothing writes nothing, and Cancel drops what the boxes held.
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

/** A day and month, with and without the year, as the reader's locale writes them. */
const dayMonth = new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short" });
const dayMonthYear = new Intl.DateTimeFormat(undefined, {
  day: "numeric",
  month: "short",
  year: "numeric",
});

/** The bounds `expires_at` must fall in for a mint `days` days ahead pressed between `before` and
 *  `after`: the dialog reads the clock at the press. */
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

// A new token holds both scopes unless the reader clears one, expires 90 days after it is made
// unless the reader picks another time, and the mint sends the set the boxes hold and that
// expiry.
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
    expect(box("Act as you", "new token").checked).toBe(true);
    expect(box("Approve and control credentials", "new token").checked).toBe(true);
    expect(within(dialog).getByRole<HTMLInputElement>("radio", { name: "90 days" }).checked).toBe(
      true
    );

    await user.click(box("Approve and control credentials", "new token"));
    expect(box("Approve and control credentials", "new token").checked).toBe(false);
    expect(box("Act as you", "new token").checked).toBe(true);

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

// Picked 30 days, the token's expiry is 30 days after the press, and the dialog says the date it
// gives before the press.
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

// Picked 366 days, the token's expiry is a minute inside the server's bound, which it measures
// from the database's clock: a reader's clock a few seconds ahead would otherwise have every such
// mint refused 400 AGENT_TOKEN_INPUT.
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

/** `at` as a date input takes it, in the reader's time zone. */
function dateValue(at: Date): string {
  return `${at.getFullYear()}-${String(at.getMonth() + 1).padStart(2, "0")}-${String(at.getDate()).padStart(2, "0")}`;
}

// A date the reader picks is the expiry at the press's time of day, from tomorrow to 366 days
// ahead; a date before or after that, or none, mints nothing, as the server would refuse it (400
// AGENT_TOKEN_INPUT).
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
    // The box left empty mints nothing.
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
    expect(date.getAttribute("aria-invalid")).toBe("true");
    // The form submitted with no control pressed, past the date box's own `max`: user-event has no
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

/** The label of each word's box in the New token dialog. */
const LABELS: Readonly<Record<DispatchTokenScope, string>> = {
  person: "Act as you",
  approve: "Approve and control credentials",
  p0: "Set P0",
  settings: "Change settings",
  "issue-create": "Create issues",
  "force-start": "Force start",
  read: "Read only",
};

/** Each word the New token dialog offers, by the label of its box, in the dialog's order. */
const MINT_BOXES: readonly (readonly [DispatchTokenScope, string])[] = (
  ["person", "approve", "p0", "settings", "issue-create", "force-start", "read"] as const
).map((scope) => [scope, LABELS[scope]] as const);

/** The Set P0 box for `subject`, or null where none is drawn: the box is drawn only once whoami
 *  names p0, so a row reads its absence here rather than through `box`, which throws. */
function setP0Box(subject: string): HTMLInputElement | null {
  return screen.queryByRole<HTMLInputElement>("checkbox", { name: `${LABELS.p0} (${subject})` });
}

/** The Set P0 box for `subject`, once it is drawn. */
function drawnSetP0Box(subject: string): Promise<HTMLInputElement> {
  return screen.findByRole<HTMLInputElement>("checkbox", { name: `${LABELS.p0} (${subject})` });
}

function issueCreateBox(subject: string): HTMLInputElement | null {
  return screen.queryByRole<HTMLInputElement>("checkbox", {
    name: `${LABELS["issue-create"]} (${subject})`,
  });
}

function drawnIssueCreateBox(subject: string): Promise<HTMLInputElement> {
  return screen.findByRole<HTMLInputElement>("checkbox", {
    name: `${LABELS["issue-create"]} (${subject})`,
  });
}

/** The dialog draws each explicit scope only once whoami names it. */
function drawnMintBoxes(): (readonly [DispatchTokenScope, HTMLInputElement])[] {
  return MINT_BOXES.flatMap(([id, label]) => {
    const drawn =
      id === "p0" || id === "settings" || id === "issue-create" || id === "force-start"
        ? screen.queryByRole<HTMLInputElement>("checkbox", { name: `${label} (new token)` })
        : box(label, "new token");
    return drawn === null ? [] : [[id, drawn] as const];
  });
}

/** The set the New token dialog's boxes hold now, in the dialog's order. */
function formHolds(): DispatchTokenScope[] {
  return drawnMintBoxes()
    .filter(([, drawn]) => drawn.checked)
    .map(([id]) => id);
}

/** The boxes to press to take the New token dialog from its start (person and approve on) to the
 *  set each key names. Each test checks the dialog holds that set before its own press, so a
 *  setup that went wrong fails as a setup and not as the row. */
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
  "person,approve,force-start": ["force-start"],
  "force-start": ["force-start", "person"],
};

/** What `GET /api/v1/whoami` answers a row: the scopes Dispatch names for the person at the
 *  browser, or a failure. */
type WhoamiAnswer = { readonly scopes: readonly string[] } | "failed";

/** A browser whoami answer naming person, approve, p0 and issue-create. */
const NAMES_ALL_OPT_IN: WhoamiAnswer = { scopes: ["person", "approve", "p0", "issue-create"] };

/** A browser whoami answer naming person, approve and p0, but no issue-create. */
const NAMES_NO_ISSUE_CREATE: WhoamiAnswer = { scopes: ["person", "approve", "p0"] };

/** The same person, as a build before p0 answers one: the two scopes it knew. */
const NAMES_NO_OPT_IN: WhoamiAnswer = { scopes: ["person", "approve"] };

/**
 * Answers the row's `GET /api/v1/whoami` with `answer` at the test network layer, and counts the
 * reads that reached it. A `held` answer is given only once `release` is called, so the page reads
 * it as a read still out until then; a row that holds it releases it in its `finally`, given or
 * not.
 */
function answerWhoami(
  answer: WhoamiAnswer,
  { held = false }: { held?: boolean } = {}
): { asked: () => number; release: () => void } {
  let asked = 0;
  const gate = Promise.withResolvers<void>();
  if (!held) gate.resolve();
  answerRequests(
    http.get("/api/v1/whoami", async () => {
      asked += 1;
      await gate.promise;
      return answer === "failed"
        ? Response.json({ code: "INTERNAL", error: "the server failed" }, { status: 500 })
        : Response.json({ kind: "user", login: "alice", scopes: [...answer.scopes] });
    })
  );
  return { asked: () => asked, release: () => gate.resolve() };
}

test("the New token dialog's Change settings starts unticked and cannot coexist with read only", async () => {
  const user = userEvent.setup();
  answerWhoami({ scopes: ["person", "approve", "p0", "settings"] });
  const restore = renderSection();
  try {
    await openNewToken(user);
    const settings = await screen.findByRole<HTMLInputElement>("checkbox", {
      name: "Change settings (new token)",
    });
    expect(settings.checked).toBe(false);
    await user.click(settings);
    expect(settings.checked).toBe(true);
    await user.click(box("Read only", "new token"));
    expect(settings.checked).toBe(false);
    expect(box("Read only", "new token").checked).toBe(true);
  } finally {
    restore();
  }
});

// The New token dialog's state table, one test per checkbox press. Read only excludes Approve,
// Set P0 and Create issues in both directions; clearing Act as you keeps independent scopes.
// Every press is taken, and the other boxes follow it without disabling any box. Whoami names
// both opt-in scopes, and each row waits for their boxes before its setup presses.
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
    press: "force-start",
    result: ["person", "approve", "force-start"],
  },
  {
    state: "with person, approve and force-start on",
    holds: ["person", "approve", "force-start"],
    press: "person",
    result: ["force-start"],
  },
  {
    state: "with force-start on alone",
    holds: ["force-start"],
    press: "read",
    result: ["read"],
  },
  {
    state: "with read on alone",
    holds: ["read"],
    press: "force-start",
    result: ["force-start"],
  },
  {
    state: "with read and person on",
    holds: ["person", "read"],
    press: "force-start",
    result: ["person", "force-start"],
  },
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
    answerWhoami({ scopes: ["person", "approve", "p0", "issue-create", "force-start"] });
    const restore = renderSection();
    try {
      await openNewToken(user);
      await drawnSetP0Box("new token");
      await drawnIssueCreateBox("new token");
      await screen.findByRole("checkbox", { name: "Force start (new token)" });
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

// A read-only token's mint sends the set its boxes hold, read among them.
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
    // The dialog opens at its start for the next token.
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await openNewToken(user);
    expect(formHolds()).toEqual(["person", "approve"]);
    expect((screen.getByLabelText("Label") as HTMLInputElement).value).toBe("");
  } finally {
    restore();
    createAgentToken.mockRestore();
  }
});

// A token that only reads and acts for nobody: the mint sends read alone.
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

// A read-only token's scopes never change, so the list shows them as labels and its Edit dialog
// shows them as words and offers no box; the dialog of a token that writes beside it keeps its Act
// as you and Approve boxes and offers no Read only.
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
    expect(box("Act as you", "architect").checked).toBe(true);
    expect(box("Approve and control credentials", "architect").checked).toBe(true);
    expect(screen.queryByRole("checkbox", { name: "Read only (architect)" })).toBeNull();
    expect(setAgentTokenScopes).not.toHaveBeenCalled();
  } finally {
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
    setAgentTokenScopes.mockRestore();
  }
});

// A live token draws its Edit and Revoke, and an ended one the toggle of the ended tokens, so the
// token table's box takes no Tab stop of its own while it lists any token (`TableShell`'s
// `holdsControls`); a list of no token draws no control, and its box keeps the browser's default.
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

/** A token labelled `name` as the list answers it, with `fields` over the fixture's. */
function tokenNamed(name: string, fields: Partial<AgentToken> = {}): AgentToken {
  return { ...token, id: `id-${name}`, name, prefix: `${name.slice(0, 4)}0000`, ...fields };
}

/** A token labelled `name` as a Dispatch without token expiry lists it: with no `expires_at` at
 *  all, which this build's type requires. */
function withoutExpiry(name: string): AgentToken {
  return Object.fromEntries(
    Object.entries(tokenNamed(name)).filter(([field]) => field !== "expires_at")
  ) as unknown as AgentToken;
}

// A Dispatch without token expiry lists its tokens with no `expires_at`, and a tab holding this
// build reads such a list during a rolling deploy or after a rollback. Each such token is live,
// and draws no date, no days left and no warning: its table row's Expires cell is empty, and its
// card's third line names when it was made and last used and nothing more. The clock is pinned,
// so the ages read the same whenever the file runs.
test("a token listed with no expires_at draws as live with no expiry, as a table and as cards", async () => {
  setSystemTime(new Date(2026, 11, 2, 12, 0, 0));
  const removeRules = cardRules(true);
  try {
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
          const row = screen
            .getAllByRole("row")
            .find((each) => each.textContent?.includes("unexp"));
          if (row === undefined) throw new Error("the token's row is not drawn");
          // Name, Token, Scopes, Created, Last used, then Expires.
          expect(row.children[5]?.textContent, "the Expires cell").toBe("");
        } else {
          const card = screen.getByRole("list", { name: "Agent tokens" }).firstElementChild;
          expect(card === null ? null : drawnText(card.lastElementChild as Element)).toBe(
            "Created 3mo ago · Used never"
          );
        }
      } finally {
        restore();
      }
    }
  } finally {
    removeRules();
  }
});

// The Edit dialog of such a token opens: its line under the title names the prefix and no
// expiry, and its scopes stand as they do for any token that writes.
test("the Edit dialog of a token listed with no expires_at opens and names no expiry", async () => {
  const user = userEvent.setup();
  const restore = renderSection([withoutExpiry("unexpiring")]);
  try {
    const dialog = await openEdit(user, "unexpiring");
    expect(within(dialog).getByText(/^dsp_unex0000/).textContent).toBe("dsp_unex0000");
    expect(dialog.textContent).not.toMatch(/Invalid|expire/i);
    expect(box("Act as you", "unexpiring").checked).toBe(true);
  } finally {
    restore();
  }
});

/** The names of the table's rows of tokens, top to bottom. */
function rowNames(): string[] {
  return screen
    .getAllByRole("row")
    .slice(1)
    .flatMap((row) => {
      const name = row.querySelector("td div[title]");
      return name === null ? [] : [name.textContent ?? ""];
    });
}

// Live tokens come first, in the list's own order, and the revoked and the expired ones stand
// below them under "Ended tokens (N)", closed. Open, each ended row is muted and shows Revoked, or
// nothing for an expired token, in place of Edit and Revoke; an expired token's expiry reads
// Expired, and a revoked one's its date.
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
    expect(screen.queryByText("revoked-first")).toBeNull();

    await user.click(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(rowNames()).toEqual(["live-second", "live-fourth", "revoked-first", "expired-third"]);
    const rows = screen.getAllByRole("row");
    const toggleRow = toggle.closest("tr");
    const rowOf = (name: string) => rows.find((row) => within(row).queryByText(name) !== null);
    // The toggle stands between the live rows and the ended ones.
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

/** The Expires cell of the token labelled `name`. */
function expiresCell(name: string): HTMLElement {
  const row = screen.getAllByRole("row").find((each) => within(each).queryByText(name) !== null);
  const time = row?.querySelectorAll("time");
  // Created, Last used where it was, then Expires: the last time of the row.
  const cell = time?.[time.length - 1];
  if (cell === undefined) throw new Error(`no Expires of ${name}`);
  return cell as HTMLElement;
}

// Within 7 days of its expiry a token's expiry shows the day and the days left in the warning
// colour, with the whole date and time as its title; at 8 days it is a plain date. The clock is
// pinned at noon, so the days left are whole days of the calendar whatever the zone.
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

// Where the column cannot hold the table its tokens need - here a phone's column - each token is
// a card of three lines: the name, which opens the token's dialog, with Edit and Revoke; the
// prefix and the scope labels; and when it was made, last used and expires, in short words, with
// the date without its year, or within 7 days the days left alone, on a phone's card in the same
// narrow words ("in 6d"), in the warning colour. An ended card names how it ended in place of the
// expiry, so no ended card shows a date without its year: a revoked token's date can be a year
// past a live one's of the same day and month. The dialog's title holds the whole name, which the
// card may cut: a phone has no hover to show it.
test("below the table's width each token is a card of three lines, and its name opens its dialog", async () => {
  const user = userEvent.setup();
  const now = new Date(2026, 11, 2, 12, 0, 0);
  setSystemTime(now);
  widths.column = 358;
  const removeRules = cardRules(false);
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
      expires_at: new Date(2027, 11, 1, 12).toISOString(),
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
    expect(drawnText(soonFacts)).toBe("Created 3mo ago · Used never · Expires in 6d");
    expect(within(soonFacts).getByText("in 6d").closest("time")?.className).toBe(inlineWarningText);

    await user.click(screen.getByRole("button", { name: "Ended tokens (2)" }));
    const ended = screen.getByRole("list", { name: "Ended tokens" });
    expect(
      Array.from(ended.children, (card) => [
        card.firstElementChild?.textContent,
        card.lastElementChild?.textContent,
      ])
    ).toEqual([
      ["revokedRevoked", "Created 3mo ago · Used never · Revoked"],
      ["expired", "Created 3mo ago · Used never · Expired"],
    ]);
    expect(ended.textContent).not.toContain(dayMonth.format(new Date(2027, 11, 1, 12)));

    await user.click(within(name).getByRole("button", { name: long }));
    const dialog = await screen.findByRole("dialog", { name: `Edit ${long}` });
    expect(within(dialog).getByRole("heading").textContent).toBe(`Edit ${long}`);
    expect(within(dialog).getByText(/^dsp_aaaa0000 · expires/).textContent).toBe(
      `dsp_aaaa0000 · expires ${dayMonthYear.format(new Date(2027, 0, 11, 12))}, in 40 days`
    );
  } finally {
    restore();
    removeRules();
  }
});

// A new token's settings are drawn as two code blocks, which scroll sideways once a line runs
// past a narrow screen, and Firefox makes a box that scrolls a Tab stop of its own: each block is
// then a region named as a code block. The test's DOM loads no stylesheet and lays nothing out,
// so the case gives the blocks their scroll and their overflow.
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
    // The blocks are named in the microtask after the commit that draws them.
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

// Settings offers Set P0, the scope a priority of 0 needs, only where Dispatch says the person at
// the browser holds it: the section reads `GET /api/v1/whoami` and draws the box, in the New
// token dialog and in the Edit dialog of each token that writes, once its scopes name p0. While
// that read has not answered, has failed, or was answered by a build before p0, no box is drawn
// and the dialog still mints. Each test below answers that read itself, in the state its name
// says.

/** The line under the Set P0 box: what a token holding p0 may do. */
const SET_P0_ALLOWS = "Makes work P0: sets P0, or moves, clears or files work under a P0 issue.";

/** The plaintext Dispatch answers each mint of these tests with. */
const MINTED = "dsp_abcdefghijklmnopqrstuvwxyz0123456789-ABCDEFG";

/** A token holding person, approve and p0: what the New token dialog makes with Set P0 ticked. */
const holdsP0: AgentToken = {
  ...token,
  id: "55555555-5555-5555-5555-555555555555",
  name: "planner",
  prefix: "PlNr5678",
  scopes: ["person", "approve", "p0"],
};

/** The mint, answered as Dispatch answers one: a new token holding the scopes the mint named. */
function answerMints(): Mock<typeof api.createAgentToken> {
  let minted = 0;
  return spyOn(api, "createAgentToken").mockImplementation(async (input) => ({
    ...token,
    expires_at: input.expires_at ?? token.expires_at,
    id: `22222222-2222-2222-2222-${String(++minted).padStart(12, "0")}`,
    name: input.name,
    scopes: input.scopes ?? null,
    token: MINTED,
  }));
}

/** Opens the New token dialog unless it is open, writes `label` in it and presses Create
 *  token. */
async function pressNewToken(user: UserEvent, label: string): Promise<void> {
  if (screen.queryByRole("dialog", { name: "New token" }) === null) await openNewToken(user);
  await writeLabel(user, label);
  await user.click(screen.getByRole("button", { name: "Create token" }));
}

test("Force start needs an explicit mint choice, can stand alone, and resets after minting", async () => {
  const user = userEvent.setup();
  answerWhoami({ scopes: ["person", "approve", "force-start"] });
  const createAgentToken = answerMints();
  const restore = renderSection();
  try {
    await openNewToken(user);
    const force = await screen.findByRole<HTMLInputElement>("checkbox", {
      name: "Force start (new token)",
    });
    expect(force.checked).toBe(false);
    await pressNewToken(user, "ordinary");
    await screen.findByRole("cell", { name: "ordinary" });
    expect(createAgentToken).toHaveBeenLastCalledWith(
      { expires_at: expect.any(String), name: "ordinary", scopes: ["person", "approve"] },
      keyedAttempt
    );
    await openEdit(user, "ordinary");
    expect(box("Force start", "ordinary").checked).toBe(false);
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await openNewToken(user);

    await user.click(box("Force start", "new token"));
    await user.click(box("Act as you", "new token"));
    expect(formHolds()).toEqual(["force-start"]);
    await pressNewToken(user, "capacity override");
    await screen.findByRole("cell", { name: "capacity override" });
    expect(createAgentToken).toHaveBeenLastCalledWith(
      { expires_at: expect.any(String), name: "capacity override", scopes: ["force-start"] },
      keyedAttempt
    );
    await openEdit(user, "capacity override");
    expect(box("Force start", "capacity override").checked).toBe(true);
    expect(box("Act as you", "capacity override").checked).toBe(false);
    expect(box("Approve and control credentials", "capacity override").checked).toBe(false);
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await openNewToken(user);
    expect(formHolds()).toEqual(["person", "approve"]);
    expect(box("Force start", "new token").checked).toBe(false);
  } finally {
    restore();
    createAgentToken.mockRestore();
  }
});

test("a holder can give Force start in Edit and clear Act as you without clearing it", async () => {
  const user = userEvent.setup();
  answerWhoami({ scopes: ["person", "approve", "force-start"] });
  const setScopes = spyOn(api, "setAgentTokenScopes").mockImplementation(async (id, scopes) => ({
    ...token,
    id,
    scopes,
  }));
  const restore = renderSection([token]);
  try {
    await openEdit(user, "architect");
    const force = await screen.findByRole<HTMLInputElement>("checkbox", {
      name: "Force start (architect)",
    });
    expect(force.checked).toBe(false);
    await user.click(force);
    expect(force.checked).toBe(true);
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await openEdit(user, "architect");
    await user.click(box("Act as you", "architect"));
    expect(box("Act as you", "architect").checked).toBe(false);
    expect(box("Force start", "architect").checked).toBe(true);
    expect(box("Approve and control credentials", "architect").checked).toBe(false);
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(setScopes).toHaveBeenLastCalledWith(token.id, ["force-start"], keyedAttempt)
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(scopeLabels("architect")).toEqual(["Force start"]);
  } finally {
    restore();
    setScopes.mockRestore();
  }
});

for (const [state, answer, held] of [
  ["has not answered", { scopes: ["person", "approve", "force-start"] }, true],
  ["names no force-start", NAMES_ALL_OPT_IN, false],
  ["failed", "failed", false],
] as const) {
  test(`when whoami ${state}, Force start is absent and edits keep an existing grant`, async () => {
    const user = userEvent.setup();
    const whoami = answerWhoami(answer, { held });
    const setScopes = spyOn(api, "setAgentTokenScopes").mockImplementation(async (id, scopes) => ({
      ...token,
      id,
      scopes,
    }));
    const createAgentToken = answerMints();
    const restore = renderSection([{ ...token, scopes: ["person", "approve", "force-start"] }]);
    try {
      await screen.findByRole("cell", { name: "architect" });
      await waitFor(() => expect(whoami.asked()).toBeGreaterThan(0));
      await openEdit(user, "architect");
      expect(screen.queryByRole("checkbox", { name: /^Force start/ })).toBeNull();
      await user.click(box("Approve and control credentials", "architect"));
      expect(box("Approve and control credentials", "architect").checked).toBe(false);
      await user.click(screen.getByRole("button", { name: "Save" }));
      await waitFor(() =>
        expect(setScopes).toHaveBeenLastCalledWith(token.id, ["person", "force-start"], keyedAttempt)
      );
      await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
      expect(scopeLabels("architect")).toEqual(["Act as you", "Force start"]);
      await openNewToken(user);
      expect(screen.queryByRole("checkbox", { name: /^Force start/ })).toBeNull();
      await pressNewToken(user, "ordinary");
      await screen.findByRole("cell", { name: "ordinary" });
      expect(createAgentToken).toHaveBeenLastCalledWith(
        { expires_at: expect.any(String), name: "ordinary", scopes: ["person", "approve"] },
        keyedAttempt
      );
    } finally {
      restore();
      whoami.release();
      setScopes.mockRestore();
      createAgentToken.mockRestore();
    }
  });
}

test("a failed current-scope refresh hides cached Force start offers and omits a ticked mint choice", async () => {
  const user = userEvent.setup();
  const whoami = spyOn(api, "whoAmIScopes").mockResolvedValue(["person", "approve", "force-start"]);
  const granted = {
    ...token,
    id: "44444444-4444-4444-4444-444444444444",
    name: "holder",
    scopes: ["person", "approve", "force-start"],
  };
  const list = spyOn(api, "listAgentTokens").mockResolvedValue([token, granted]);
  const create = answerMints();
  const setScopes = spyOn(api, "setAgentTokenScopes").mockImplementation(async (id, scopes) => ({
    ...(id === granted.id ? granted : token),
    scopes,
  }));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={client}>
        <AgentTokensSection />
      </QueryClientProvider>
    );
    await openEdit(user, "architect");
    const architect = await screen.findByRole<HTMLInputElement>("checkbox", {
      name: "Force start (architect)",
    });
    expect(architect.checked).toBe(false);
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await openEdit(user, "holder");
    expect(box("Force start", "holder").checked).toBe(true);
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await openNewToken(user);
    await user.click(await screen.findByRole("checkbox", { name: "Force start (new token)" }));
    whoami.mockRejectedValue(new Error("scope refresh failed"));
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["whoami-scopes"] });
    });
    expect(client.getQueryState(["whoami-scopes"])?.status).toBe("error");
    expect(client.getQueryData<readonly string[]>(["whoami-scopes"])).toContain("force-start");
    await waitFor(() =>
      expect(screen.queryByRole("checkbox", { name: /^Force start/ })).toBeNull()
    );
    expect(box("Act as you", "new token").checked).toBe(true);
    expect(box("Approve and control credentials", "new token").checked).toBe(true);
    // Submit the same dialog, without letting a close clear the hidden choice.
    await pressNewToken(user, "after failed refresh");
    await screen.findByRole("cell", { name: "after failed refresh" });
    expect(create).toHaveBeenCalledWith(
      { expires_at: expect.any(String), name: "after failed refresh", scopes: ["person", "approve"] },
      keyedAttempt
    );
    await openEdit(user, "holder");
    expect(screen.queryByRole("checkbox", { name: "Force start (holder)" })).toBeNull();
    await user.click(box("Approve and control credentials", "holder"));
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(setScopes).toHaveBeenCalledWith(granted.id, ["person", "force-start"], keyedAttempt)
    );
  } finally {
    cleanup();
    client.clear();
    whoami.mockRestore();
    list.mockRestore();
    create.mockRestore();
    setScopes.mockRestore();
  }
});

test("once whoami names p0, the New token dialog draws Set P0, clear, with the line saying what it allows", async () => {
  const user = userEvent.setup();
  answerWhoami(NAMES_ALL_OPT_IN);
  const restore = renderSection();

  try {
    await openNewToken(user);
    const setP0 = await drawnSetP0Box("new token");
    expect(setP0.checked).toBe(false);
    expect(formHolds()).toEqual(["person", "approve"]);
    expect(
      within(setP0.closest("form") as HTMLFormElement).getByText(SET_P0_ALLOWS)
    ).toBeInTheDocument();
  } finally {
    restore();
  }
});

test("while whoami has not answered, the New token dialog draws no Set P0 and mints person and approve; once it names p0, the box is drawn, clear", async () => {
  const user = userEvent.setup();
  const whoami = answerWhoami(NAMES_ALL_OPT_IN, { held: true });
  const createAgentToken = answerMints();
  const restore = renderSection();

  try {
    await openNewToken(user);
    expect(setP0Box("new token")).toBeNull();
    await pressNewToken(user, "reviewer");
    await waitFor(() =>
      expect(createAgentToken).toHaveBeenCalledWith(
        { expires_at: expect.any(String), name: "reviewer", scopes: ["person", "approve"] },
        keyedAttempt
      )
    );
    await screen.findByText(MINTED);
    await openNewToken(user);
    expect(setP0Box("new token")).toBeNull();

    whoami.release();
    expect((await drawnSetP0Box("new token")).checked).toBe(false);
    expect(formHolds()).toEqual(["person", "approve"]);
  } finally {
    restore();
    whoami.release();
    createAgentToken.mockRestore();
  }
});

// A whoami that names no p0 is a Dispatch of the build before, which mints no p0; one that failed
// says nothing of it. Neither draws the box anywhere, and the dialog mints as it did before p0.
// The read is asserted to have been made, since a section that never asked would draw no box
// either.
for (const [state, answer] of [
  ["was answered by a build before p0", NAMES_NO_OPT_IN],
  ["failed", "failed"],
] as const) {
  test(`a whoami that ${state} draws no Set P0 in the New token dialog or in a token's Edit dialog, and the dialog still mints person and approve with nothing else on the page broken`, async () => {
    const user = userEvent.setup();
    const whoami = answerWhoami(answer);
    const createAgentToken = answerMints();
    const restore = renderSection([token]);

    try {
      await screen.findByRole("cell", { name: "dsp_AbCdEf12" });
      await waitFor(() =>
        expect(whoami.asked(), "the reads of GET /api/v1/whoami").toBeGreaterThan(0)
      );
      await openEdit(user, "architect");
      expect(setP0Box("architect")).toBeNull();
      expect(box("Act as you", "architect").checked).toBe(true);
      expect(box("Approve and control credentials", "architect").checked).toBe(true);
      await user.click(screen.getByRole("button", { name: "Cancel" }));

      await openNewToken(user);
      expect(setP0Box("new token")).toBeNull();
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

// The Edit dialog shows Set P0 ticked for a token that holds p0 and clear for one that does not,
// and Save sends the whole set, since the PATCH replaces it.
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
    expect((await drawnSetP0Box("planner")).checked).toBe(true);
    await user.click(screen.getByRole("button", { name: "Cancel" }));

    await openEdit(user, "architect");
    const architect = await drawnSetP0Box("architect");
    expect(architect.checked).toBe(false);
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

// Until whoami names p0, the Edit dialog of a token that holds it draws no Set P0 box, and a
// change made there keeps p0 all the same: Save sends the token's whole set, and that set keeps
// each word the token holds that the dialog does not draw, so no change drops p0 in silence.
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
      // The read is in the state the test names: asked, and held, answered or failed.
      await waitFor(() =>
        expect(whoami.asked(), "the reads of GET /api/v1/whoami").toBeGreaterThan(0)
      );
      await openEdit(user, "planner");
      expect(setP0Box("planner")).toBeNull();
      expect(box("Approve and control credentials", "planner").checked).toBe(true);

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

// A read-only token's scopes never change, so its Edit dialog offers no Set P0 either, while the
// dialog of a token that writes beside it does.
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
    expect((await drawnSetP0Box("architect")).checked).toBe(false);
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
    expect(setP0Box("new token")?.checked).toBe(false);
  } finally {
    restore();
    createAgentToken.mockRestore();
  }
});

// Create issues is drawn on its own: a whoami that names issue-create and no p0 draws Create
// issues and no Set P0, and the New token dialog still starts with Act as you and Approve alone.
test("whoami can offer Create issues without Set P0, and the New token dialog still starts with person and approve", async () => {
  const user = userEvent.setup();
  answerWhoami({ scopes: ["person", "approve", "issue-create"] });
  const restore = renderSection();

  try {
    await openNewToken(user);
    const createIssues = await drawnIssueCreateBox("new token");
    expect(createIssues.checked).toBe(false);
    expect(setP0Box("new token")).toBeNull();
    expect(formHolds()).toEqual(["person", "approve"]);
  } finally {
    restore();
  }
});

// No mint holds issue-create unless the reader ticks Create issues, and it may hold it alone or
// beside person, with or without approve. The New token dialog opens again at person and approve,
// with Create issues and Set P0 clear.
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
      expect(issueCreateBox("new token")?.checked).toBe(false);
      expect(setP0Box("new token")?.checked).toBe(false);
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

// A token's Edit dialog clears and ticks Create issues like any other box: the box writes nothing
// until Save, and each Save sends the token's whole set, without issue-create or with it again.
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
    expect(createIssues.checked).toBe(true);
    await user.click(createIssues);
    expect(issueCreateBox("architect")?.checked).toBe(false);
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
    expect((await drawnIssueCreateBox("architect")).checked).toBe(false);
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
    expect((await drawnIssueCreateBox("architect")).checked).toBe(true);
    expect(box(LABELS.person, "architect").checked).toBe(true);
    expect(box(LABELS.approve, "architect").checked).toBe(true);
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(setAgentTokenScopes).toHaveBeenCalledTimes(2);
  } finally {
    restore();
    setAgentTokenScopes.mockRestore();
  }
});

// Until whoami names issue-create, neither dialog draws Create issues. A Save in the Edit dialog of
// a token that holds issue-create keeps it all the same, and a mint still sends the default
// person and approve. Once a held read names issue-create, both dialogs draw the box.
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

      if (held) {
        await act(async () => whoami.release());
        expect((await drawnIssueCreateBox("new token")).checked).toBe(false);
      }
      await user.click(screen.getByRole("button", { name: "Cancel" }));
      await openEdit(user, "planner");
      expect(box(LABELS.approve, "planner").checked).toBe(false);
      if (held) {
        expect((await drawnIssueCreateBox("planner")).checked).toBe(true);
        expect((await drawnSetP0Box("planner")).checked).toBe(true);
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

// A read-only token's scopes never change, so its Edit dialog offers no Create issues either,
// while whoami names issue-create and the New token dialog draws the box.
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

/** A live token labelled `name`, made `offsetMs` from now: after a press when positive, before
 *  it when negative. */
function madeAt(id: string, name: string, offsetMs: number): AgentToken {
  return { ...token, created_at: new Date(Date.now() + offsetMs).toISOString(), id, name };
}

/** The Settings token section, its mint answered `409 KEY_COMMITTED` and its list then read as
 *  `listed`; the list read before the press holds those of `listed` made before it, which the page
 *  tells apart from the lost mint's by id. `confirmAnswers` answers each `window.confirm` in
 *  turn, and `boxes` are the New token dialog's boxes pressed before Create token. */
async function mintLostWith(
  user: UserEvent,
  listed: AgentToken[],
  confirmAnswers: boolean[] = [],
  boxes: readonly DispatchTokenScope[] = []
) {
  const now = Date.now();
  const listAgentTokens = spyOn(api, "listAgentTokens")
    .mockResolvedValueOnce(listed.filter((made) => Date.parse(made.created_at) <= now))
    .mockResolvedValue(listed);
  // Held, and given inside `act` after the press, as docs/testing/the-act-rule-of-a-dispatch-unit-test.md ("The act rule of a Dispatch
  // unit test") says.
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
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  render(
    <QueryClientProvider client={queryClient}>
      <AgentTokensSection />
    </QueryClientProvider>
  );
  // The tokens made before the press share the fixture's prefix.
  await screen.findAllByRole("cell", { name: "dsp_AbCdEf12" });
  await openNewToken(user);
  await writeLabel(user, "reviewer");
  for (const scope of boxes) await user.click(box(LABELS[scope], "new token"));
  await user.click(screen.getByRole("button", { name: "Create token" }));
  await act(async () => {
    lostMint.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }));
  });
  await screen.findByTestId("landed-without-answer");
  return {
    asked,
    createAgentToken,
    restore: () => {
      cleanup();
      queryClient.clear();
      window.confirm = originalConfirm;
      listAgentTokens.mockRestore();
      createAgentToken.mockRestore();
      revokeAgentToken.mockRestore();
    },
    revokeAgentToken,
    user,
  };
}

/** What the replace offer asks before it revokes `made`. */
function confirmFor(made: AgentToken): string {
  return `Revoke “${made.name}”, created ${new Date(made.created_at).toLocaleString()}? Agents using it stop working at once, and a new token “${made.name}” is minted in its place.`;
}

// A mint Dispatch made and lost the answer to (`409 KEY_COMMITTED`) made a token whose value,
// shown only once, is gone. The dialog closes and lets go of its label, so a second press mints
// nothing, and the section says the value was lost. Once the list is read again, the one live
// token of that label made since the press - never an older one of the same label - is offered
// for revoking, and the reader confirms it by its label and when it was made before it is revoked
// and another minted, to the expiry the lost one had.
test("a mint answered KEY_COMMITTED offers the one token made since the press, confirmed first", async () => {
  jest.useFakeTimers();
  const older = madeAt("older", "reviewer", -86_400_000);
  const lost = madeAt("lost", "reviewer", 60_000);
  const page = await mintLostWith(userOnFakeClock(), [lost, older, token], [false, true]);

  try {
    expect(screen.getByTestId("landed-without-answer").textContent).toBe(
      "Token “reviewer” was made, but Dispatch lost its answer, so it may take a moment to appear. Its value is shown only once and was lost with the answer, so revoke it and mint another."
    );
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    // New token opens on an empty label, and a press of it as it opens mints nothing. The form
    // submitted with no control pressed: user-event has no form for submit.
    await openNewToken(page.user);
    const label = screen.getByLabelText<HTMLInputElement>("Label");
    expect(label.value).toBe("");
    fireEvent.submit(label.closest("form") as HTMLFormElement);
    await tick(20);
    expect(page.createAgentToken).toHaveBeenCalledTimes(1);
    await page.user.click(screen.getByRole("button", { name: "Cancel" }));

    const replace = await screen.findByRole("button", { name: "Revoke it and mint another" });
    // Cancelled: nothing revoked.
    await page.user.click(replace);
    expect(page.asked).toEqual([confirmFor(lost)]);
    await tick(20);
    expect(page.revokeAgentToken).not.toHaveBeenCalled();

    // The revoke's answer is held as the lost mint's was, and given inside `act` once it is out.
    const revoked = Promise.withResolvers<void>();
    page.revokeAgentToken.mockReturnValueOnce(revoked.promise);
    await page.user.click(replace);
    await waitFor(() => expect(page.revokeAgentToken).toHaveBeenCalledWith(lost.id, keyedAttempt));
    await act(async () => {
      revoked.resolve();
    });
    await waitFor(() => expect(page.createAgentToken).toHaveBeenCalledTimes(2));
    // The replacement holds what the lost token held, to the same expiry.
    expect(page.createAgentToken.mock.calls[1]?.[0]).toEqual({
      expires_at: lost.expires_at,
      name: "reviewer",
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

// No live token of that label made since the press is listed - only an older one of the same
// label, and a revoked new one: the section says so and revokes nothing, and offers no button.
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

// More than one live token of that label was made since the press (another tab minted one
// too): the section lists them, newest first, and the reader picks the one to revoke, confirming
// it by when it was made; only that one is revoked.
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
    expect(picks.map((pick) => pick.textContent)).toEqual([
      `Revoke the one created ${new Date(second.created_at).toLocaleString()}`,
      `Revoke the one created ${new Date(first.created_at).toLocaleString()}`,
    ]);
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

// The Edit dialog's Save, a token's Revoke and the New token dialog's Create token are each held
// while their write is out, by `aria-disabled`, never `disabled` (`pressHeld`): the control the
// reader pressed keeps the focus, and a second press sends nothing. While Save's change is out,
// the dialog's scope boxes are held too, so a press of one changes nothing.
test.each([
  {
    name: "Save",
    open: async (user: UserEvent) => {
      await openEdit(user, "architect");
      await user.click(box("Approve and control credentials", "architect"));
    },
  },
  { name: "Revoke architect", open: async (_user: UserEvent) => {} },
  {
    name: "Create token",
    open: async (user: UserEvent) => {
      await openNewToken(user);
      await writeLabel(user, "reviewer");
    },
  },
] as const)(
  "$name, held while its write is out, keeps the focus, and a second press sends nothing",
  async ({ name, open }) => {
    const user = userEvent.setup();
    const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([
      { ...token, scopes: ["person"] },
    ]);
    // The writes' answer, held until the case refuses it inside `act`.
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
      await pressHeld(user, screen.getByRole("button", { name }), {
        name,
        sent: () => writes.reduce((count, write) => count + write.mock.calls.length, 0),
      });
      if (name === "Save") {
        const approve = box("Approve and control credentials", "architect");
        expect(approve.getAttribute("aria-disabled")).toBe("true");
        await user.click(approve);
        expect(approve.checked).toBe(true);
      }
    } finally {
      await act(async () => answer.reject(new ApiError(403, { code: "FORBIDDEN", error: "no" })));
      cleanup();
      queryClient.clear();
      window.confirm = originalConfirm;
      listAgentTokens.mockRestore();
      for (const write of writes) write.mockRestore();
    }
  }
);

// A scope change Dispatch refuses stands in its Edit dialog, which stays open on the boxes the
// reader chose, with its Retry.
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
    expect(box("Approve and control credentials", "architect").checked).toBe(true);
    expect(scopeLabels("architect")).toEqual(["Act as you"]);
  } finally {
    restore();
    setAgentTokenScopes.mockRestore();
  }
});

// The lost mint's replace offer is held while its revoke, and the mint after it, are out, by
// `aria-disabled`, never `disabled` (`pressHeld`): the button the reader pressed keeps the focus,
// and a second press asks nothing and sends nothing.
test.each([
  { made: ["lost"], name: "Revoke it and mint another" },
  { made: ["first", "second"], name: "Revoke the one created" },
] as const)(
  "$name, held while its revoke is out, keeps the focus, and a second press sends nothing",
  async ({ made, name }) => {
    const listed = made.map((id, index) => madeAt(id, "reviewer", 60_000 * (index + 1)));
    const page = await mintLostWith(userEvent.setup(), [...listed, token], [true]);
    // The revoke's answer, held until the case gives it inside `act`.
    const revoked = Promise.withResolvers<void>();
    page.revokeAgentToken.mockReturnValue(revoked.promise);

    try {
      const [pressed] = await screen.findAllByRole("button", { name: new RegExp(`^${name}`) });
      if (pressed === undefined) throw new Error(`The section drew no ${name}`);
      await pressHeld(page.user, pressed, {
        name,
        sent: () => page.revokeAgentToken.mock.calls.length,
      });
      expect(page.asked).toHaveLength(1);
    } finally {
      await act(async () => revoked.resolve());
      page.restore();
    }
  }
);

// A lost mint's replacement holds what the lost token held, read included: a read-only token's
// replacement is read only too, never a token that writes.
test("a lost read-only mint is replaced by a read-only token", async () => {
  const lost: AgentToken = { ...madeAt("lost", "reviewer", 60_000), scopes: ["read", "person"] };
  const page = await mintLostWith(userEvent.setup(), [lost, token], [true], ["approve", "read"]);

  try {
    // The lost mint asked for a read-only token.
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

/** The token section with `listed` read, and the list then asked again - as another tab's
 *  change or a refresh would ask it - with that read's answer held on `staleRead`, so it is still
 *  out when a write the section makes lands. */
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

/** The prefix cell of every token the section lists, top to bottom. */
function listedPrefixes(): (string | null)[] {
  return screen.getAllByRole("cell", { name: /^dsp_/ }).map((cell) => cell.textContent);
}

// A list read still out when a mint's answer lands was asked before the token existed: landing
// after the answer, it would drop the new token from the list the reader just saw it join.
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
    // The answer gives up the read still out and asks for the list again, after the mint: Dispatch
    // lists the new token then.
    page.listAgentTokens.mockResolvedValueOnce([reviewer, token]);
    await act(async () => {
      minted.resolve({ ...reviewer, token: "dsp_ZyXw9876abcdefghijklmnopqrstuvwxyz0123456789" });
    });
    await waitFor(() => expect(listedPrefixes()).toEqual(["dsp_ZyXw9876", "dsp_AbCdEf12"]));

    // The read asked before the mint answers the list without the new token.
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

// A list read still out when a revoke's answer lands was asked while the token was live: landing
// after the answer, it would show the revoked token live again, with its Revoke offered.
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
    // The answer gives up the read still out and asks for the list again, after the revoke:
    // Dispatch lists the token revoked then.
    page.listAgentTokens.mockResolvedValueOnce([{ ...token, revoked_at: "2026-09-13T00:00:00Z" }]);
    await act(async () => {
      revoked.resolve();
    });
    await user.click(await screen.findByRole("button", { name: "Ended tokens (1)" }));
    await waitFor(() => expect(screen.queryByText("Revoked")).not.toBeNull());

    // The read asked before the revoke answers the token live.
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

// A list read still out when a scope change's answer lands was asked before the change: landing
// after the answer, it would put back the labels the reader just saw the change replace.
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
    // The answer gives up the read still out and asks for the list again, after the change:
    // Dispatch lists the token with both scopes then.
    page.listAgentTokens.mockResolvedValueOnce([both]);
    await act(async () => {
      changed.resolve(both);
    });
    await waitFor(() => expect(scopeLabels("architect")).toEqual(["Act as you", "Approve"]));

    // The read asked before the change answers the token with Act as you alone.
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

// A mint the reader stopped may have been made: the dialog says so, and that its Retry asks again
// under the mint's key, rather than a failure it cannot know of.
test("a mint the reader stopped says Retry asks again under its key", async () => {
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([]);
  const createAgentToken = spyOn(api, "createAgentToken").mockRejectedValue(
    new NetworkError("/api/v1/me/agent-tokens", new TypeError("Failed to fetch"))
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={queryClient}>
        <AgentTokensSection />
      </QueryClientProvider>
    );
    jest.useFakeTimers();
    const user = userOnFakeClock();
    await pressNewToken(user, "reviewer");
    await stopTheLateWrite(queryClient);
    // The alert's paragraph, without its Retry button's name, in the dialog the mint was pressed
    // in.
    const dialog = screen.getByRole("dialog", { name: "New token" });
    expect(within(dialog).getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the new agent token", "made", {
        method: "POST",
        stopped: new SendStoppedError(),
      })
    );
  } finally {
    realClock();
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
    createAgentToken.mockRestore();
  }
});
