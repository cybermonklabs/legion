import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import type { CredentialCapabilities } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the submit site below is a form submitted with no control pressed, which user-event has no form for
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { onRealTurns, realClock, settle, tick } from "../../__tests__/fake-clock";
import { pressHeld } from "../../__tests__/held-press";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { TABLE_SHELL } from "../../__tests__/table-shell";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import type { AgentToken, CreatedAgentToken, DispatchTokenScope } from "../../api/types";
import { SCROLLER_LABELS } from "../../components/scroller-labels";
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

beforeEach(() => {
  capabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
});
afterEach(() => capabilities.mockRestore());

/** The ten resource scopes, stated independently of the production choices and defaults. */
const RESOURCE_SCOPES = [
  "inbox",
  "asks",
  "messages",
  "people",
  "subscribers",
  "documents",
  "comments",
  "credentials",
  "claims",
  "results",
] as const satisfies readonly WritingTokenScope[];

const DEFAULT_SCOPES = [...RESOURCE_SCOPES, "approve"] as const;
const NEW_FORM_SCOPES = [...DEFAULT_SCOPES, "issue-create"] as const;

const token: AgentToken = {
  created_at: "2026-09-12T00:00:00Z",
  id: "11111111-1111-1111-1111-111111111111",
  last_used_at: null,
  name: "architect",
  prefix: "AbCdEf12",
  revoked_at: null,
  scopes: [...DEFAULT_SCOPES],
};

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

    expect(await screen.findByRole("cell", { name: "dsp_AbCdEf12…" })).toBeDefined();
    expect(screen.getByText("Never used")).toBeDefined();

    await user.click(screen.getByLabelText("Token label"));
    await user.paste("reviewer");
    await user.click(screen.getByRole("button", { name: "New token" }));

    const plaintext = "dsp_abcdefghijklmnopqrstuvwxyz0123456789-ABCDEFG";
    const origin = window.location.origin;
    const config = JSON.stringify(
      { dispatch: { enabled: true, serverUrl: origin, token: plaintext } },
      null,
      2
    );
    expect(await screen.findByText(plaintext)).toBeDefined();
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
    await waitFor(() => expect(screen.getByText("Revoked")).toBeDefined());
    expect(screen.queryByRole("button", { name: "Revoke architect" })).not.toBeInTheDocument();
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
// `dispatch_sign_in` among them, the block is not drawn and the mint form stands alone.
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
        expect(screen.getByRole("link", { name: "Machine login" }), name).toHaveAttribute(
          "href",
          "/credentials/machine"
        );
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
    await user.click(screen.getByLabelText("Token label"));
    await user.paste("reviewer");
    await user.click(screen.getByRole("button", { name: "New token" }));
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

/** The box labelled `label` for `subject`, as a checkbox the test can read and click. */
function box(label: string, subject: string): HTMLInputElement {
  return screen.getByRole("checkbox", { name: `${label} (${subject})` }) as HTMLInputElement;
}

// A row shows each resource independently of Approve and writes back the whole set, since the
// PATCH replaces it. A token that writes is offered no Read only box, and no PATCH sends `read`:
// no token that writes becomes read only.
test("a token's row shows the scopes it holds, and each change sends the whole set", async () => {
  const user = userEvent.setup();
  const messagesOnly: AgentToken = { ...token, scopes: ["messages"] };
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([messagesOnly]);
  const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes").mockImplementation(
    async (id: string, scopes: WritingTokenScope[]) => ({ ...messagesOnly, id, scopes })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  try {
    render(
      <QueryClientProvider client={queryClient}>
        <AgentTokensSection />
      </QueryClientProvider>
    );

    await screen.findByRole("cell", { name: "dsp_AbCdEf12…" });
    for (const scope of RESOURCE_SCOPES) {
      expect(box(LABELS[scope], "architect").checked).toBe(scope === "messages");
    }
    expect(box(LABELS.approve, "architect").checked).toBe(false);

    await user.click(box(LABELS.approve, "architect"));
    await waitFor(() =>
      expect(setAgentTokenScopes).toHaveBeenCalledWith(
        messagesOnly.id,
        ["messages", "approve"],
        keyedAttempt
      )
    );
    await waitFor(() => expect(box(LABELS.approve, "architect").checked).toBe(true));
    expect(box(LABELS.messages, "architect").checked).toBe(true);
    expect(screen.queryByRole("checkbox", { name: "Read only (architect)" })).toBeNull();

    await user.click(box(LABELS.messages, "architect"));
    await waitFor(() =>
      expect(setAgentTokenScopes).toHaveBeenLastCalledWith(
        messagesOnly.id,
        ["approve"],
        keyedAttempt
      )
    );
    await waitFor(() => expect(box(LABELS.messages, "architect").checked).toBe(false));
    expect(box(LABELS.approve, "architect").checked).toBe(true);
    for (const call of setAgentTokenScopes.mock.calls) expect(call[1]).not.toContain("read");
  } finally {
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
    setAgentTokenScopes.mockRestore();
  }
});

// A new token starts with every resource, Approve and, once whoami names it, Create issues.
// Clearing the other boxes mints messages alone.
test("the mint form starts with every scope of B1 and sends the set the reader chose", async () => {
  const user = userEvent.setup();
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([]);
  const createAgentToken = spyOn(api, "createAgentToken").mockResolvedValue({
    ...token,
    id: "22222222-2222-2222-2222-222222222222",
    name: "reviewer",
    scopes: ["messages"],
    token: "dsp_abcdefghijklmnopqrstuvwxyz0123456789-ABCDEFG",
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  try {
    render(
      <QueryClientProvider client={queryClient}>
        <AgentTokensSection />
      </QueryClientProvider>
    );

    expect((await drawnIssueCreateBox("new token")).checked).toBe(true);
    expect(formHolds()).toEqual([...NEW_FORM_SCOPES]);

    for (const scope of NEW_FORM_SCOPES) {
      if (scope !== "messages") await user.click(box(LABELS[scope], "new token"));
    }
    expect(formHolds()).toEqual(["messages"]);

    await user.click(screen.getByLabelText("Token label"));
    await user.paste("reviewer");
    await user.click(screen.getByRole("button", { name: "New token" }));
    await waitFor(() =>
      expect(createAgentToken).toHaveBeenCalledWith(
        { name: "reviewer", scopes: ["messages"] },
        keyedAttempt
      )
    );
  } finally {
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
    createAgentToken.mockRestore();
  }
});

/** The label of each word's box on the mint form. */
const LABELS: Readonly<Record<DispatchTokenScope, string>> = {
  inbox: "Inbox",
  asks: "Asks",
  messages: "Messages",
  people: "People",
  subscribers: "Subscriptions",
  documents: "Documents",
  comments: "Comments",
  credentials: "Credential lists",
  claims: "Claims",
  results: "Check results",
  approve: "Approve documents and decisions",
  p0: "Set P0",
  "issue-create": "Create issues",
  read: "Read only",
};

/** Each word the mint form offers, by the label of its box, in the form's order. */
const MINT_BOXES: readonly (readonly [DispatchTokenScope, string])[] = (
  [...RESOURCE_SCOPES, "approve", "p0", "issue-create", "read"] as const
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

/** The mint form's boxes drawn now, in form order. Set P0 and Create issues appear only once
 *  whoami names their scopes; every other box must be drawn from the start. */
function drawnMintBoxes(): (readonly [DispatchTokenScope, HTMLInputElement])[] {
  return MINT_BOXES.flatMap(([id, label]) => {
    const drawn =
      id === "p0" || id === "issue-create"
        ? screen.queryByRole<HTMLInputElement>("checkbox", { name: `${label} (new token)` })
        : box(label, "new token");
    return drawn === null ? [] : [[id, drawn] as const];
  });
}

/** The set the mint form's boxes hold now, in the form's order. */
function formHolds(): DispatchTokenScope[] {
  return drawnMintBoxes()
    .filter(([, drawn]) => drawn.checked)
    .map(([id]) => id);
}

/** The presses that take the mint form's default grant to each starting state. Each row checks
 *  that starting state before its event. */
const SETUP: Record<string, readonly DispatchTokenScope[]> = {
  [NEW_FORM_SCOPES.join(",")]: [],
  [DEFAULT_SCOPES.join(",")]: ["issue-create"],
  [RESOURCE_SCOPES.join(",")]: ["approve", "issue-create"],
  [[...DEFAULT_SCOPES, "p0"].join(",")]: ["p0", "issue-create"],
  [[...RESOURCE_SCOPES, "read"].join(",")]: ["read"],
  [[...RESOURCE_SCOPES, "issue-create"].join(",")]: ["approve"],
  [[...DEFAULT_SCOPES, "p0", "issue-create"].join(",")]: ["p0"],
  "": [...DEFAULT_SCOPES, "issue-create"],
  p0: [...DEFAULT_SCOPES, "issue-create", "p0"],
  "issue-create": [...DEFAULT_SCOPES],
  read: ["read", ...RESOURCE_SCOPES],
};

/** The Settings token section listing `listed`, none unless given, its mint form at its start. */
function renderMintForm(listed: AgentToken[] = []): () => void {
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

/** What `GET /api/v1/whoami` answers a row: the scopes Dispatch names for the person at the
 *  browser, or a failure. */
type WhoamiAnswer = { readonly scopes: readonly string[] } | "failed";

const NAMES_ALL_OPT_IN: WhoamiAnswer = {
  scopes: [...DEFAULT_SCOPES, "p0", "issue-create"],
};

const NAMES_NO_ISSUE_CREATE: WhoamiAnswer = { scopes: [...DEFAULT_SCOPES, "p0"] };

const NAMES_NO_OPT_IN: WhoamiAnswer = { scopes: [...DEFAULT_SCOPES] };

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

/** The words a writing token's row draws a box for, in the row's order. */
const WRITING_WORDS = [
  ...RESOURCE_SCOPES,
  "approve",
  "p0",
  "issue-create",
] as const satisfies readonly WritingTokenScope[];

/** The row of the live token labelled `subject`: the one that draws its Revoke, which a revoked
 *  token of the same label does not. */
function liveRow(subject: string): HTMLElement {
  const row = screen.getByRole("button", { name: `Revoke ${subject}` }).closest("tr");
  if (row === null) throw new Error(`The section drew Revoke ${subject} in no row`);
  return row;
}

/** The words whose boxes the live token `subject`'s row draws ticked, in the row's order. */
function rowTicks(subject: string): WritingTokenScope[] {
  const row = within(liveRow(subject));
  return WRITING_WORDS.filter((word) => {
    const drawn = row.queryByRole("checkbox", { name: `${LABELS[word]} (${subject})` });
    return (drawn as HTMLInputElement | null)?.checked === true;
  });
}

/** A row of the mint form: the set its boxes hold (`holds`), the boxes then pressed in turn, and
 *  the set they hold after. */
interface MintFormRow {
  state: string;
  event: string;
  holds: readonly DispatchTokenScope[];
  presses: readonly DispatchTokenScope[];
  result: readonly DispatchTokenScope[];
}

/** Each press changes a stored token's whole set; `result` is what its row then shows. */
interface StoredTokenRow {
  state: string;
  event: string;
  stored: readonly WritingTokenScope[];
  presses: readonly WritingTokenScope[];
  sent: readonly (readonly WritingTokenScope[])[];
  result: readonly WritingTokenScope[];
}

// Whoami names both optional boxes in these rows; the setup waits until both are drawn.
const STATE_TABLE: readonly (MintFormRow | StoredTokenRow)[] = [
  {
    state: "at its start",
    event: "no press",
    holds: NEW_FORM_SCOPES,
    presses: [],
    result: NEW_FORM_SCOPES,
  },
  {
    state: "with every resource and approve on",
    event: "clearing Messages",
    holds: DEFAULT_SCOPES,
    presses: ["messages"],
    result: [
      "inbox",
      "asks",
      "people",
      "subscribers",
      "documents",
      "comments",
      "credentials",
      "claims",
      "results",
      "approve",
    ],
  },
  {
    state: "with every resource and approve on",
    event: "clearing Approve",
    holds: DEFAULT_SCOPES,
    presses: ["approve"],
    result: RESOURCE_SCOPES,
  },
  {
    state: "with nothing on",
    event: "ticking Approve",
    holds: [],
    presses: ["approve"],
    result: ["approve"],
  },
  {
    state: "with every resource and approve on",
    event: "ticking Read only",
    holds: DEFAULT_SCOPES,
    presses: ["read"],
    result: [...RESOURCE_SCOPES, "read"],
  },
  {
    state: "with every resource and read on",
    event: "ticking Approve",
    holds: [...RESOURCE_SCOPES, "read"],
    presses: ["approve"],
    result: DEFAULT_SCOPES,
  },
  {
    state: "with every resource and read on",
    event: "ticking Set P0",
    holds: [...RESOURCE_SCOPES, "read"],
    presses: ["p0"],
    result: [...RESOURCE_SCOPES, "p0"],
  },
  {
    state: "with every resource, approve and p0 on",
    event: "ticking Read only",
    holds: [...DEFAULT_SCOPES, "p0"],
    presses: ["read"],
    result: [...RESOURCE_SCOPES, "read"],
  },
  {
    state: "with every resource and read on",
    event: "clearing Messages",
    holds: [...RESOURCE_SCOPES, "read"],
    presses: ["messages"],
    result: [
      "inbox",
      "asks",
      "people",
      "subscribers",
      "documents",
      "comments",
      "credentials",
      "claims",
      "results",
      "read",
    ],
  },
  {
    state: "with every resource and read on",
    event: "clearing each resource box",
    holds: [...RESOURCE_SCOPES, "read"],
    presses: RESOURCE_SCOPES,
    result: ["read"],
  },
  {
    state: "with nothing on",
    event: "ticking Set P0",
    holds: [],
    presses: ["p0"],
    result: ["p0"],
  },
  {
    state: "with every resource, approve and p0 on",
    event: "clearing Approve",
    holds: [...DEFAULT_SCOPES, "p0"],
    presses: ["approve"],
    result: [...RESOURCE_SCOPES, "p0"],
  },
  {
    state: "with p0 on alone",
    event: "clearing Set P0",
    holds: ["p0"],
    presses: ["p0"],
    result: [],
  },
  {
    state: "with every resource and approve on",
    event: "ticking Create issues",
    holds: DEFAULT_SCOPES,
    presses: ["issue-create"],
    result: NEW_FORM_SCOPES,
  },
  {
    state: "with read on alone",
    event: "ticking Create issues",
    holds: ["read"],
    presses: ["issue-create"],
    result: ["issue-create"],
  },
  {
    state: "with every resource and read on",
    event: "ticking Create issues",
    holds: [...RESOURCE_SCOPES, "read"],
    presses: ["issue-create"],
    result: [...RESOURCE_SCOPES, "issue-create"],
  },
  {
    state: "with issue-create on alone",
    event: "ticking Read only",
    holds: ["issue-create"],
    presses: ["read"],
    result: ["read"],
  },
  {
    state: "with every resource and issue-create on",
    event: "ticking Read only",
    holds: [...RESOURCE_SCOPES, "issue-create"],
    presses: ["read"],
    result: [...RESOURCE_SCOPES, "read"],
  },
  {
    state: "with every resource, approve, p0 and issue-create on",
    event: "ticking Read only",
    holds: [...DEFAULT_SCOPES, "p0", "issue-create"],
    presses: ["read"],
    result: [...RESOURCE_SCOPES, "read"],
  },
  {
    state: "with every resource, approve and issue-create on",
    event: "clearing Approve",
    holds: NEW_FORM_SCOPES,
    presses: ["approve"],
    result: [...RESOURCE_SCOPES, "issue-create"],
  },
  {
    state: "with every resource, approve, p0 and issue-create on",
    event: "clearing Messages",
    holds: [...DEFAULT_SCOPES, "p0", "issue-create"],
    presses: ["messages"],
    result: [
      ...RESOURCE_SCOPES.filter((scope) => scope !== "messages"),
      "approve",
      "p0",
      "issue-create",
    ],
  },
  {
    state: "with issue-create on alone",
    event: "clearing Create issues",
    holds: ["issue-create"],
    presses: ["issue-create"],
    result: [],
  },
  {
    state: "a stored token holding every resource, approve and issue-create",
    event: "clearing Create issues",
    stored: NEW_FORM_SCOPES,
    presses: ["issue-create"],
    sent: [DEFAULT_SCOPES],
    result: DEFAULT_SCOPES,
  },
];

for (const row of STATE_TABLE) {
  if ("stored" in row) {
    const sent = row.sent.map((scopes) => scopes.join(" and ")).join(", then ") || "nothing";
    const holds = row.result.join(" and ");
    test(`${row.state}: ${row.event} sends ${sent}, and its row holds ${holds}`, () =>
      changeStoredToken(row, row.presses));
    continue;
  }
  const result = row.result.length === 0 ? "nothing" : row.result.join(" and ");
  test(`the mint form ${row.state}: ${row.event} leaves ${result} on`, async () => {
    const user = userEvent.setup();
    answerWhoami(NAMES_ALL_OPT_IN);
    const restore = renderMintForm();
    try {
      await drawnSetP0Box("new token");
      await drawnIssueCreateBox("new token");
      expect(screen.getAllByRole("checkbox")).toEqual(
        MINT_BOXES.map(([, label]) =>
          screen.getByRole("checkbox", { name: `${label} (new token)` })
        )
      );
      expect(formHolds()).toEqual([...NEW_FORM_SCOPES]);
      for (const scope of SETUP[row.holds.join(",")] ?? []) {
        await user.click(box(LABELS[scope], "new token"));
      }
      expect(formHolds()).toEqual([...row.holds]);

      for (const scope of row.presses) {
        await user.click(box(LABELS[scope], "new token"));
      }
      expect(formHolds()).toEqual([...row.result]);
      for (const [, drawn] of drawnMintBoxes()) expect(drawn.disabled).toBe(false);
    } finally {
      restore();
    }
  });
}

/** Runs a stored token's row of `STATE_TABLE` that presses `presses`, the boxes of its row: its
 *  starting boxes, each PATCH the presses send, and what the row then shows it holds. */
async function changeStoredToken(
  row: StoredTokenRow,
  presses: readonly WritingTokenScope[]
): Promise<void> {
  const user = userEvent.setup();
  answerWhoami(NAMES_ALL_OPT_IN);
  const stored: AgentToken = { ...token, scopes: [...row.stored] };
  const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes").mockImplementation(
    async (id: string, scopes: WritingTokenScope[]) => ({ ...stored, id, scopes })
  );
  const restore = renderMintForm([stored]);
  try {
    expect((await drawnSetP0Box("architect")).checked).toBe(false);
    await drawnIssueCreateBox("architect");
    expect(rowTicks("architect")).toEqual([...row.stored]);
    for (const [index, scope] of presses.entries()) {
      await user.click(box(LABELS[scope], "architect"));
      // The row takes its next press only once this change has answered (`held`).
      await waitFor(() => {
        expect(rowTicks("architect")).toEqual([...(row.sent[index] ?? [])]);
        expect(box(LABELS[scope], "architect")).not.toHaveAttribute("aria-disabled");
      });
    }
    expect(setAgentTokenScopes).toHaveBeenCalledTimes(row.sent.length);
    for (const [index, scopes] of row.sent.entries()) {
      expect(setAgentTokenScopes).toHaveBeenNthCalledWith(
        index + 1,
        stored.id,
        [...scopes],
        keyedAttempt
      );
    }
    expect(rowTicks("architect")).toEqual([...row.result]);
  } finally {
    restore();
    setAgentTokenScopes.mockRestore();
  }
}

// A read-only token's mint sends the set its boxes hold, read among them.
test("the mint form sends read and the new scopes for a token that reads as its person", async () => {
  const user = userEvent.setup();
  const createAgentToken = spyOn(api, "createAgentToken").mockResolvedValue({
    ...token,
    id: "22222222-2222-2222-2222-222222222222",
    name: "reader",
    scopes: [...RESOURCE_SCOPES, "read"],
    token: "dsp_abcdefghijklmnopqrstuvwxyz0123456789-ABCDEFG",
  });
  const restore = renderMintForm();

  try {
    await user.click(box(LABELS.approve, "new token"));
    await user.click(box("Read only", "new token"));
    expect(formHolds()).toEqual([...RESOURCE_SCOPES, "read"]);
    await user.click(screen.getByLabelText("Token label"));
    await user.paste("reader");
    await user.click(screen.getByRole("button", { name: "New token" }));
    await waitFor(() =>
      expect(createAgentToken).toHaveBeenCalledWith(
        { name: "reader", scopes: [...RESOURCE_SCOPES, "read"] },
        keyedAttempt
      )
    );
    // The form is back at its start for the next token.
    await waitFor(() => expect(formHolds()).toEqual([...NEW_FORM_SCOPES]));
  } finally {
    restore();
    createAgentToken.mockRestore();
  }
});

// A token that only reads and acts for nobody: the mint sends read alone.
test("the mint form sends read alone for a token that only reads", async () => {
  const user = userEvent.setup();
  const createAgentToken = spyOn(api, "createAgentToken").mockResolvedValue({
    ...token,
    id: "44444444-4444-4444-4444-444444444444",
    name: "plain-reader",
    scopes: ["read"],
    token: "dsp_abcdefghijklmnopqrstuvwxyz0123456789-HIJKLMN",
  });
  const restore = renderMintForm();

  try {
    for (const scope of SETUP.read ?? []) await user.click(box(LABELS[scope], "new token"));
    expect(formHolds()).toEqual(["read"]);
    await user.click(screen.getByLabelText("Token label"));
    await user.paste("plain-reader");
    await user.click(screen.getByRole("button", { name: "New token" }));
    await waitFor(() =>
      expect(createAgentToken).toHaveBeenCalledWith(
        { name: "plain-reader", scopes: ["read"] },
        keyedAttempt
      )
    );
  } finally {
    restore();
    createAgentToken.mockRestore();
  }
});

// A read-only token's scopes never change, so its row shows them as words and offers no box; the
// row of a token that writes beside it keeps its resource and Approve boxes and offers no Read
// only.
test("a read-only token's row shows its scopes and offers no box to change them", async () => {
  const reader: AgentToken = {
    ...token,
    id: "33333333-3333-3333-3333-333333333333",
    name: "reader",
    scopes: ["read", ...RESOURCE_SCOPES],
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

    const shown = await screen.findByRole("list", { name: "What reader may do" });
    expect(Array.from(shown.querySelectorAll("li"), (item) => item.textContent)).toEqual([
      ...RESOURCE_SCOPES.map((scope) => LABELS[scope]),
      "Read only",
    ]);
    for (const [, label] of MINT_BOXES) {
      expect(screen.queryByRole("checkbox", { name: `${label} (reader)` })).toBeNull();
    }
    for (const scope of DEFAULT_SCOPES) {
      expect(box(LABELS[scope], "architect").checked).toBe(true);
    }
    expect(screen.queryByRole("checkbox", { name: "Read only (architect)" })).toBeNull();
    expect(setAgentTokenScopes).not.toHaveBeenCalled();
  } finally {
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
    setAgentTokenScopes.mockRestore();
  }
});

// A token not revoked draws its Revoke, so the token table's box takes no Tab stop of its own
// (`TableShell`'s `holdsControls`); a list of revoked tokens draws no control - their scope boxes
// are disabled and no Revoke is offered - and its box keeps the browser's default.
test("the token table's box takes tabindex -1 while a token is live, and none while every token is revoked", async () => {
  let restore = renderMintForm([{ ...token, revoked_at: "2026-09-13T00:00:00Z" }]);
  try {
    const revoked = await screen.findByRole("table", { name: "Agent tokens" });
    expect(within(revoked).getByText("Revoked")).toBeDefined();
    expect(revoked.closest(TABLE_SHELL)?.hasAttribute("tabindex")).toBe(false);
    restore();
    restore = renderMintForm([token]);
    const revoke = await screen.findByRole("button", { name: "Revoke architect" });
    expect(revoke.closest(TABLE_SHELL)?.getAttribute("tabindex")).toBe("-1");
  } finally {
    restore();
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
  const restore = renderMintForm();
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
// the browser holds it: the section reads `GET /api/v1/whoami` and draws the box, on the mint form
// and on the row of each token that writes, once its scopes name p0. While that read has not
// answered, has failed, or was answered by a build before p0, no box is drawn and the form still
// mints. Each test below answers that read itself, in the state its name says.

/** The line under the Set P0 box: what a token holding p0 may do. */
const SET_P0_ALLOWS = "Makes work P0: sets P0, or moves, clears or files work under a P0 issue.";

/** The plaintext Dispatch answers each mint of these tests with. */
const MINTED = "dsp_abcdefghijklmnopqrstuvwxyz0123456789-ABCDEFG";

/** A token holding the default scopes and p0: what the mint form makes with Set P0 ticked. */
const holdsP0: AgentToken = {
  ...token,
  id: "55555555-5555-5555-5555-555555555555",
  name: "planner",
  prefix: "PlNr5678",
  scopes: [...DEFAULT_SCOPES, "p0"],
};

/** The mint, answered as Dispatch answers one: a new token holding the scopes the mint named. */
function answerMints(): Mock<typeof api.createAgentToken> {
  return spyOn(api, "createAgentToken").mockImplementation(async (input) => ({
    ...token,
    id: "22222222-2222-2222-2222-222222222222",
    name: input.name,
    scopes: input.scopes ?? null,
    token: MINTED,
  }));
}

/** Writes `label` in the mint form and presses New token. */
async function pressNewToken(user: UserEvent, label: string): Promise<void> {
  await user.click(screen.getByLabelText("Token label"));
  await user.paste(label);
  await user.click(screen.getByRole("button", { name: "New token" }));
}

test("once whoami names p0, the mint form draws Set P0, clear, with the line saying what it allows", async () => {
  answerWhoami(NAMES_NO_ISSUE_CREATE);
  const restore = renderMintForm();

  try {
    const setP0 = await drawnSetP0Box("new token");
    expect(setP0.checked).toBe(false);
    expect(formHolds()).toEqual([...DEFAULT_SCOPES]);
    expect(
      within(setP0.closest("form") as HTMLFormElement).getByText(SET_P0_ALLOWS)
    ).toBeInTheDocument();
  } finally {
    restore();
  }
});

test("while whoami has not answered, the mint form draws no Set P0 and mints the scopes of B1; once it names p0, the box is drawn, clear", async () => {
  const user = userEvent.setup();
  const whoami = answerWhoami(NAMES_NO_ISSUE_CREATE, { held: true });
  const createAgentToken = answerMints();
  const restore = renderMintForm();

  try {
    expect(setP0Box("new token")).toBeNull();
    await pressNewToken(user, "reviewer");
    await waitFor(() =>
      expect(createAgentToken).toHaveBeenCalledWith(
        { name: "reviewer", scopes: [...DEFAULT_SCOPES] },
        keyedAttempt
      )
    );
    await screen.findByText(MINTED);
    expect(setP0Box("new token")).toBeNull();

    whoami.release();
    expect((await drawnSetP0Box("new token")).checked).toBe(false);
    expect(formHolds()).toEqual([...DEFAULT_SCOPES]);
  } finally {
    restore();
    whoami.release();
    createAgentToken.mockRestore();
  }
});

// A whoami that names no p0 is a Dispatch of the build before, which mints no p0; one that failed
// says nothing of it. Neither draws the box anywhere, and the form mints as it did before p0. The
// read is asserted to have been made, since a section that never asked would draw no box either.
for (const [state, answer] of [
  ["was answered by a build before p0", NAMES_NO_OPT_IN],
  ["failed", "failed"],
] as const) {
  test(`a whoami that ${state} draws no Set P0 on the mint form or on a token's row, and the form still mints the scopes of B1 with nothing else on the page broken`, async () => {
    const user = userEvent.setup();
    const whoami = answerWhoami(answer);
    const createAgentToken = answerMints();
    const restore = renderMintForm([token]);

    try {
      await screen.findByRole("cell", { name: "dsp_AbCdEf12…" });
      await waitFor(() =>
        expect(whoami.asked(), "the reads of GET /api/v1/whoami").toBeGreaterThan(0)
      );
      expect(setP0Box("new token")).toBeNull();
      expect(setP0Box("architect")).toBeNull();
      for (const scope of DEFAULT_SCOPES) {
        expect(box(LABELS[scope], "architect").checked).toBe(true);
      }

      await pressNewToken(user, "reviewer");
      await waitFor(() =>
        expect(createAgentToken).toHaveBeenCalledWith(
          { name: "reviewer", scopes: [...DEFAULT_SCOPES] },
          keyedAttempt
        )
      );
      await screen.findByText(MINTED);
      expect(setP0Box("new token")).toBeNull();
      expect(setP0Box("architect")).toBeNull();
      expect(setP0Box("reviewer")).toBeNull();
      expect(formHolds()).toEqual([...DEFAULT_SCOPES]);
      expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    } finally {
      restore();
      createAgentToken.mockRestore();
    }
  });
}

test("with whoami naming p0, ticking Set P0 and pressing New token sends the scopes of B1 and p0", async () => {
  const user = userEvent.setup();
  answerWhoami(NAMES_NO_ISSUE_CREATE);
  const createAgentToken = answerMints();
  const restore = renderMintForm();

  try {
    await user.click(await drawnSetP0Box("new token"));
    expect(formHolds()).toEqual([...DEFAULT_SCOPES, "p0"]);
    await pressNewToken(user, "planner");
    await waitFor(() =>
      expect(createAgentToken).toHaveBeenCalledWith(
        { name: "planner", scopes: [...DEFAULT_SCOPES, "p0"] },
        keyedAttempt
      )
    );
    await screen.findByText(MINTED);
  } finally {
    restore();
    createAgentToken.mockRestore();
  }
});

// The row shows Set P0 ticked for a token that holds p0 and clear for one that does not, and a
// change sends the whole set, since the PATCH replaces it.
test("with whoami naming p0, a writing token's row shows Set P0 as the token holds it, and ticking it sends the token's whole set with p0", async () => {
  const user = userEvent.setup();
  answerWhoami(NAMES_ALL_OPT_IN);
  const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes").mockImplementation(
    async (id: string, scopes: WritingTokenScope[]) => ({ ...token, id, scopes })
  );
  const restore = renderMintForm([token, holdsP0]);

  try {
    const architect = await drawnSetP0Box("architect");
    expect(architect.checked).toBe(false);
    expect(setP0Box("planner")?.checked).toBe(true);

    await user.click(architect);
    await waitFor(() =>
      expect(setAgentTokenScopes).toHaveBeenCalledWith(
        token.id,
        [...DEFAULT_SCOPES, "p0"],
        keyedAttempt
      )
    );
    await waitFor(() => expect(setP0Box("architect")?.checked).toBe(true));
    for (const scope of DEFAULT_SCOPES) {
      expect(box(LABELS[scope], "architect").checked).toBe(true);
    }
    for (const call of setAgentTokenScopes.mock.calls) expect(call[1]).not.toContain("read");
  } finally {
    restore();
    setAgentTokenScopes.mockRestore();
  }
});

// Until whoami names p0, the row of a token that holds it draws no Set P0 box, and a change made on
// that row keeps p0 all the same: the change sends the token's whole set, and that set keeps each
// word the token holds that the row does not draw, so no change drops p0 in silence.
for (const [state, answer, held] of [
  ["has not answered", NAMES_ALL_OPT_IN, true],
  ["was answered by a build before p0", NAMES_NO_OPT_IN, false],
  ["failed", "failed", false],
] as const) {
  test(`while whoami ${state}, the row of a token holding p0 draws no Set P0, and clearing Approve sends the new scopes and p0`, async () => {
    const user = userEvent.setup();
    const whoami = answerWhoami(answer, { held });
    const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes").mockImplementation(
      async (id: string, scopes: WritingTokenScope[]) => ({ ...holdsP0, id, scopes })
    );
    const restore = renderMintForm([holdsP0]);

    try {
      await screen.findByRole("cell", { name: "dsp_PlNr5678…" });
      // The read is in the state the test names: asked, and held, answered or failed.
      await waitFor(() =>
        expect(whoami.asked(), "the reads of GET /api/v1/whoami").toBeGreaterThan(0)
      );
      expect(setP0Box("planner")).toBeNull();
      expect(box(LABELS.approve, "planner").checked).toBe(true);

      await user.click(box(LABELS.approve, "planner"));
      await waitFor(() =>
        expect(setAgentTokenScopes).toHaveBeenCalledWith(
          holdsP0.id,
          [...RESOURCE_SCOPES, "p0"],
          keyedAttempt
        )
      );
      await waitFor(() => expect(box(LABELS.approve, "planner").checked).toBe(false));
      for (const scope of RESOURCE_SCOPES) {
        expect(box(LABELS[scope], "planner").checked).toBe(true);
      }
      expect(setP0Box("planner")).toBeNull();
    } finally {
      restore();
      whoami.release();
      setAgentTokenScopes.mockRestore();
    }
  });
}

// A read-only token's scopes never change, so its row offers no Set P0 either, while the row of a
// token that writes beside it does.
test("with whoami naming p0, a read-only token's row offers no Set P0 box", async () => {
  answerWhoami(NAMES_ALL_OPT_IN);
  const reader: AgentToken = {
    ...token,
    id: "33333333-3333-3333-3333-333333333333",
    name: "reader",
    scopes: ["read", ...RESOURCE_SCOPES],
  };
  const restore = renderMintForm([reader, token]);

  try {
    expect((await drawnSetP0Box("architect")).checked).toBe(false);
    expect(setP0Box("reader")).toBeNull();
    const shown = screen.getByRole("list", { name: "What reader may do" });
    expect(Array.from(shown.querySelectorAll("li"), (item) => item.textContent)).toEqual([
      ...RESOURCE_SCOPES.map((scope) => LABELS[scope]),
      "Read only",
    ]);
  } finally {
    restore();
  }
});

test("with whoami naming p0, the mint form after a mint with Set P0 ticked is back at the scopes of B1, with Set P0 clear", async () => {
  const user = userEvent.setup();
  answerWhoami(NAMES_NO_ISSUE_CREATE);
  const createAgentToken = answerMints();
  const restore = renderMintForm();

  try {
    await user.click(await drawnSetP0Box("new token"));
    expect(formHolds()).toEqual([...DEFAULT_SCOPES, "p0"]);
    await pressNewToken(user, "planner");
    await waitFor(() => expect(createAgentToken).toHaveBeenCalledTimes(1));
    await screen.findByText(MINTED);

    await waitFor(() => expect(formHolds()).toEqual([...DEFAULT_SCOPES]));
    expect(setP0Box("new token")?.checked).toBe(false);
  } finally {
    restore();
    createAgentToken.mockRestore();
  }
});

test("whoami can offer Create issues without Set P0, and the mint starts with issue-create ticked", async () => {
  answerWhoami({ scopes: [...NEW_FORM_SCOPES] });
  const restore = renderMintForm();

  try {
    const createIssues = await drawnIssueCreateBox("new token");
    expect(createIssues.checked).toBe(true);
    expect(setP0Box("new token")).toBeNull();
    expect(formHolds()).toEqual([...NEW_FORM_SCOPES]);
  } finally {
    restore();
  }
});

for (const row of [
  { name: "alone", press: [...DEFAULT_SCOPES], scopes: ["issue-create"] },
  {
    name: "beside messages",
    press: DEFAULT_SCOPES.filter((scope) => scope !== "messages"),
    scopes: ["messages", "issue-create"],
  },
  { name: "beside every scope of B1", press: [], scopes: NEW_FORM_SCOPES },
] as const) {
  test(`the mint form grants issue-create ${row.name}, then resets to its post-client defaults`, async () => {
    const user = userEvent.setup();
    answerWhoami(NAMES_ALL_OPT_IN);
    const createAgentToken = answerMints();
    const restore = renderMintForm();

    try {
      expect((await drawnIssueCreateBox("new token")).checked).toBe(true);
      for (const scope of row.press) await user.click(box(LABELS[scope], "new token"));
      expect(formHolds()).toEqual([...row.scopes]);
      await pressNewToken(user, "creator");
      await waitFor(() =>
        expect(createAgentToken).toHaveBeenCalledWith(
          { name: "creator", scopes: [...row.scopes] },
          keyedAttempt
        )
      );
      await screen.findByText(MINTED);
      await waitFor(() => expect(formHolds()).toEqual([...NEW_FORM_SCOPES]));
      expect(issueCreateBox("new token")?.checked).toBe(true);
      expect(setP0Box("new token")?.checked).toBe(false);
    } finally {
      restore();
      createAgentToken.mockRestore();
    }
  });
}

test("a token row adds issue-create by sending the whole set", async () => {
  const user = userEvent.setup();
  answerWhoami(NAMES_ALL_OPT_IN);
  const creator: AgentToken = { ...token, scopes: [...DEFAULT_SCOPES] };
  const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes").mockImplementation(
    async (id: string, scopes: WritingTokenScope[]) => ({ ...creator, id, scopes })
  );
  const restore = renderMintForm([creator]);

  try {
    const createIssues = await drawnIssueCreateBox("architect");
    expect(createIssues.checked).toBe(false);
    await user.click(createIssues);
    await waitFor(() =>
      expect(setAgentTokenScopes).toHaveBeenNthCalledWith(
        1,
        token.id,
        [...NEW_FORM_SCOPES],
        keyedAttempt
      )
    );
    await waitFor(() => expect(issueCreateBox("architect")?.checked).toBe(true));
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
  test(`while whoami ${state}, Settings hides Create issues and preserves held issue-create when Approve changes`, async () => {
    const user = userEvent.setup();
    const whoami = answerWhoami(answer, { held });
    const creator: AgentToken = {
      ...holdsP0,
      scopes: [...DEFAULT_SCOPES, "p0", "issue-create"],
    };
    const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes").mockImplementation(
      async (id: string, scopes: WritingTokenScope[]) => ({ ...creator, id, scopes })
    );
    const createAgentToken = answerMints();
    const restore = renderMintForm([creator]);

    try {
      await screen.findByRole("cell", { name: "dsp_PlNr5678…" });
      await waitFor(() => expect(whoami.asked()).toBeGreaterThan(0));
      expect(issueCreateBox("new token")).toBeNull();
      expect(issueCreateBox("planner")).toBeNull();
      await user.click(box(LABELS.approve, "planner"));
      await waitFor(() =>
        expect(setAgentTokenScopes).toHaveBeenCalledWith(
          creator.id,
          [...RESOURCE_SCOPES, "p0", "issue-create"],
          keyedAttempt
        )
      );
      await waitFor(() => expect(box(LABELS.approve, "planner").checked).toBe(false));
      expect(issueCreateBox("planner")).toBeNull();

      await pressNewToken(user, "default");
      await waitFor(() =>
        expect(createAgentToken).toHaveBeenCalledWith(
          { name: "default", scopes: [...DEFAULT_SCOPES] },
          keyedAttempt
        )
      );
      await screen.findByText(MINTED);
      expect(issueCreateBox("new token")).toBeNull();
      expect(formHolds()).toEqual([...DEFAULT_SCOPES]);

      if (held) {
        await act(async () => whoami.release());
        expect((await drawnIssueCreateBox("planner")).checked).toBe(true);
        expect((await drawnIssueCreateBox("new token")).checked).toBe(true);
      }
    } finally {
      restore();
      whoami.release();
      setAgentTokenScopes.mockRestore();
      createAgentToken.mockRestore();
    }
  });
}

test("a read-only token's row never offers Create issues even when whoami names it", async () => {
  answerWhoami(NAMES_ALL_OPT_IN);
  const reader: AgentToken = { ...token, name: "reader", scopes: ["read", ...RESOURCE_SCOPES] };
  const restore = renderMintForm([reader]);

  try {
    await drawnIssueCreateBox("new token");
    expect(issueCreateBox("reader")).toBeNull();
    expect(
      within(screen.getByRole("list", { name: "What reader may do" })).queryByRole("checkbox")
    ).toBeNull();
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
 *  turn, and `boxes` are the mint form's boxes pressed before New token. */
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
  // Held, and given inside `act` after the press, as docs/testing.md ("The act rule of a Dispatch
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
  await screen.findAllByRole("cell", { name: "dsp_AbCdEf12…" });
  const label = screen.getByLabelText<HTMLInputElement>("Token label");
  await user.click(label);
  await user.paste("reviewer");
  for (const scope of boxes) await user.click(box(LABELS[scope], "new token"));
  await user.click(screen.getByRole("button", { name: "New token" }));
  await act(async () => {
    lostMint.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }));
  });
  await screen.findByTestId("landed-without-answer");
  return {
    asked,
    createAgentToken,
    label,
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
// shown only once, is gone. The form lets go of its label, so a second press mints nothing, and
// says the value was lost. Once the list is read again, the one live token of that label made
// since the press - never an older one of the same label - is offered for revoking, and the
// reader confirms it by its label and when it was made before it is revoked and another minted.
test("a mint answered KEY_COMMITTED offers the one token made since the press, confirmed first", async () => {
  jest.useFakeTimers();
  const older = madeAt("older", "reviewer", -86_400_000);
  const lost = madeAt("lost", "reviewer", 60_000);
  const page = await mintLostWith(userOnFakeClock(), [lost, older, token], [false, true]);

  try {
    expect(screen.getByTestId("landed-without-answer").textContent).toBe(
      "Token “reviewer” was made, but Dispatch lost its answer, so it may take a moment to appear. Its value is shown only once and was lost with the answer, so revoke it and mint another."
    );
    expect(page.label.value).toBe("");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    // The form submitted with no control pressed: user-event has no form for submit.
    fireEvent.submit(page.label.closest("form") as HTMLFormElement);
    await tick(20);
    expect(page.createAgentToken).toHaveBeenCalledTimes(1);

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
    // The replacement holds what the lost token held.
    expect(page.createAgentToken.mock.calls[1]?.[0]).toEqual({
      name: "reviewer",
      scopes: [...DEFAULT_SCOPES],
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
        "No live token “reviewer” made since you pressed New token is listed, so none was revoked."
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
        "2 live tokens “reviewer” were made since you pressed New token. Pick the one to revoke:"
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

// A token's scope box, its Revoke and New token are each held while their write is out, by
// `aria-disabled`, never `disabled` (`pressHeld`): the control the reader pressed keeps the focus,
// and a second press sends nothing.
test.each([
  { name: "Approve documents and decisions (architect)", press: " ", role: "checkbox" },
  { name: "Revoke architect", press: "{Enter}", role: "button" },
  { name: "New token", press: "{Enter}", role: "button" },
] as const)(
  "$name, held while its write is out, keeps the focus, and a second press sends nothing",
  async ({ name, press, role }) => {
    const user = userEvent.setup();
    const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([
      { ...token, scopes: [...RESOURCE_SCOPES] },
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
      await screen.findByRole("cell", { name: "dsp_AbCdEf12…" });
      await user.click(screen.getByLabelText("Token label"));
      await user.paste("reviewer");
      await pressHeld(user, screen.getByRole(role, { name }), {
        name,
        press,
        sent: () => writes.reduce((count, write) => count + write.mock.calls.length, 0),
      });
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
  const lost: AgentToken = {
    ...madeAt("lost", "reviewer", 60_000),
    scopes: ["read", ...RESOURCE_SCOPES],
  };
  const page = await mintLostWith(userEvent.setup(), [lost, token], [true], ["approve", "read"]);

  try {
    // The lost mint asked for a read-only token.
    expect(page.createAgentToken.mock.calls[0]?.[0]).toEqual({
      name: "reviewer",
      scopes: [...RESOURCE_SCOPES, "read"],
    });
    await page.user.click(
      await screen.findByRole("button", { name: "Revoke it and mint another" })
    );
    await waitFor(() => expect(page.revokeAgentToken).toHaveBeenCalledWith(lost.id, keyedAttempt));
    await waitFor(() => expect(page.createAgentToken).toHaveBeenCalledTimes(2));
    expect(page.createAgentToken.mock.calls[1]?.[0]).toEqual({
      name: "reviewer",
      scopes: [...RESOURCE_SCOPES, "read"],
    });
  } finally {
    page.restore();
  }
});

/** The token section with `listed` read, and the list then asked again - as another tab's
 *  change or a refresh would ask it - with that read's answer held on `staleRead`, so it is still
 *  out when a write the row makes lands. */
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
  await screen.findByRole("cell", { name: "dsp_AbCdEf12…" });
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
    await user.click(screen.getByLabelText("Token label"));
    await user.paste("reviewer");
    await user.click(screen.getByRole("button", { name: "New token" }));
    await waitFor(() => expect(createAgentToken).toHaveBeenCalledTimes(1));
    // The answer gives up the read still out and asks for the list again, after the mint: Dispatch
    // lists the new token then.
    page.listAgentTokens.mockResolvedValueOnce([reviewer, token]);
    await act(async () => {
      minted.resolve({ ...reviewer, token: "dsp_ZyXw9876abcdefghijklmnopqrstuvwxyz0123456789" });
    });
    await waitFor(() => expect(listedPrefixes()).toEqual(["dsp_ZyXw9876…", "dsp_AbCdEf12…"]));

    // The read asked before the mint answers the list without the new token.
    await act(async () => {
      page.staleRead.resolve([token]);
      await settle();
    });
    expect(listedPrefixes()).toEqual(["dsp_ZyXw9876…", "dsp_AbCdEf12…"]);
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
// after the answer, it would clear the box the reader just saw the change tick.
test("a list read asked before a scope change answered does not put back the scopes it replaced", async () => {
  const user = userEvent.setup();
  const messagesOnly: AgentToken = { ...token, scopes: ["messages"] };
  const withApprove: AgentToken = { ...messagesOnly, scopes: ["messages", "approve"] };
  const page = await renderWithListReadOut([messagesOnly]);
  const changed = Promise.withResolvers<AgentToken>();
  const setAgentTokenScopes = spyOn(api, "setAgentTokenScopes").mockReturnValue(changed.promise);

  try {
    await user.click(box(LABELS.approve, "architect"));
    await waitFor(() =>
      expect(setAgentTokenScopes).toHaveBeenCalledWith(
        messagesOnly.id,
        ["messages", "approve"],
        keyedAttempt
      )
    );
    // The answer gives up the read still out and asks for the list again, after the change:
    // Dispatch lists the token with messages and approve then.
    page.listAgentTokens.mockResolvedValueOnce([withApprove]);
    await act(async () => {
      changed.resolve(withApprove);
    });
    await waitFor(() => expect(box(LABELS.approve, "architect").checked).toBe(true));

    // The read asked before the change answers the token with messages alone.
    await act(async () => {
      page.staleRead.resolve([messagesOnly]);
      await settle();
    });
    expect(box(LABELS.approve, "architect").checked).toBe(true);
    expect(box(LABELS.messages, "architect").checked).toBe(true);
    expect(page.listAgentTokens).toHaveBeenCalledTimes(3);
  } finally {
    page.restore();
    setAgentTokenScopes.mockRestore();
  }
});

// A mint the reader stopped may have been made: the form says so, and that its Retry asks again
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
    await user.click(screen.getByLabelText("Token label"));
    await user.paste("reviewer");
    await user.click(screen.getByRole("button", { name: "New token" }));
    await stopTheLateWrite(queryClient);
    expect(createAgentToken).toHaveBeenCalledWith(
      { name: "reviewer", scopes: [...DEFAULT_SCOPES] },
      keyedAttempt
    );
    const key = createAgentToken.mock.calls[0]?.[1].key;
    expect(key).toEqual(expect.any(String));
    // The alert's paragraph, without its Retry button's name.
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the new agent token", "made", {
        method: "POST",
        stopped: new SendStoppedError(),
      })
    );

    const attemptsBeforeRetry = createAgentToken.mock.calls.length;
    const retried = Promise.withResolvers<CreatedAgentToken>();
    createAgentToken.mockReturnValueOnce(retried.promise);
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await onRealTurns(
      () => createAgentToken.mock.calls.length > attemptsBeforeRetry,
      "the stopped mint's Retry to send another attempt"
    );
    expect(createAgentToken).toHaveBeenLastCalledWith(
      { name: "reviewer", scopes: [...DEFAULT_SCOPES] },
      expect.objectContaining({ key })
    );
    await act(async () => {
      retried.resolve({ ...token, name: "reviewer", token: MINTED });
    });
    expect(await screen.findByText(MINTED)).toBeInTheDocument();
  } finally {
    realClock();
    cleanup();
    queryClient.clear();
    listAgentTokens.mockRestore();
    createAgentToken.mockRestore();
  }
});
