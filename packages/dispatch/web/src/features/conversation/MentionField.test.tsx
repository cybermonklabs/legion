import { beforeAll, expect, spyOn, test } from "bun:test";
import { type DispatchWritingBoxRow, dispatchWritingBox } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { COMPOSING, KEY_CODE_229, pressInputMethodKey } from "../../__tests__/input-method-keys";
import {
  BELOW_VIEW_AT,
  COLUMN_PLACES,
  landingFrom,
  layOutColumn,
  watchMoves,
} from "../../__tests__/laid-out-rows";
import { renderWithQueries } from "../../__tests__/query-provider";
import { installResizeObserver } from "../../__tests__/scroll-box";
import {
  architectureTree,
  issueCollaborators,
  plannerAgent,
  searchResponse,
} from "../../__tests__/search-fixture";
import { api } from "../../api/client";
import type { SearchResult } from "../../api/types";
import { pageComposer } from "../../theme/classes";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { RefPickerDoor } from "../refs/ref-picker";
import { MentionField, type MentionFieldHandle } from "./MentionField";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

interface HostKeys {
  readonly fromField: string[];
  readonly fromWindow: string[];
}

interface HeldWrites {
  draw?: () => void;
  holding: boolean;
}

function Host({
  doors,
  held,
  initialBody = "",
  inline,
  keys,
  writing,
}: {
  doors?: readonly RefPickerDoor[];
  held?: HeldWrites;
  initialBody?: string;
  inline: boolean;
  keys: HostKeys;
  writing: DispatchWritingBoxRow;
}): ReactNode {
  const [body, setBody] = useState(initialBody);
  return (
    <>
      <MentionField
        body={body}
        doors={doors}
        inline={inline}
        issueKey="CORE-1"
        label="Comment"
        onChange={(change) => {
          if (held?.holding) {
            held.draw = () => setBody(change.body);
            return;
          }
          setBody(change.body);
        }}
        onKeyDown={(event) => keys.fromField.push(event.key)}
        writing={writing}
      />
      {held === undefined ? null : <input aria-label="Elsewhere" defaultValue="elsewhere" />}
    </>
  );
}

function renderField(
  writing = dispatchWritingBox("conversation-composer", "comment"),
  inline = false,
  held?: HeldWrites,
  initialBody = "",
  {
    doors,
    hits = [],
  }: { readonly doors?: readonly RefPickerDoor[]; readonly hits?: readonly SearchResult[] } = {}
) {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([plannerAgent()]);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([]);
  const getIssueCollaborators = spyOn(api, "getIssueCollaborators").mockResolvedValue(
    issueCollaborators({
      people: [{ kind: "user", last_at: null, login: "alice@example.com", reasons: ["assignee"] }],
    })
  );
  const getArchitecture = spyOn(api, "getArchitecture").mockResolvedValue(architectureTree());
  const search = spyOn(api, "search").mockResolvedValue(searchResponse(hits));
  const keys: HostKeys = { fromField: [], fromWindow: [] };
  const windowKeys = (event: KeyboardEvent) => keys.fromWindow.push(event.key);
  window.addEventListener("keydown", windowKeys);
  const view = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider
        client={
          new QueryClient({
            defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
          })
        }
      >
        <Host
          doors={doors}
          held={held}
          initialBody={initialBody}
          inline={inline}
          keys={keys}
          writing={writing}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    container: view.container,
    keys,
    search,
    restore: () => {
      window.removeEventListener("keydown", windowKeys);
      search.mockRestore();
      getArchitecture.mockRestore();
      getIssueCollaborators.mockRestore();
      listAgents.mockRestore();
      listUsers.mockRestore();
      view.unmount();
    },
  };
}

const PLANNER_ROW = { name: /^Planner\b/ } as const;

test("an open picker takes the arrows, Enter, Tab and Escape ahead of the host", async () => {
  const user = userEvent.setup();
  const { keys, restore } = renderField();

  try {
    const field = screen.getByRole("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("@");
    await screen.findByRole("option", PLANNER_ROW);
    keys.fromField.length = 0;
    keys.fromWindow.length = 0;
    await user.keyboard("{ArrowDown}");
    await user.keyboard("{ArrowUp}");
    await user.keyboard("{Escape}");
    expect(keys.fromField).toEqual([]);
    expect(keys.fromWindow).toEqual([]);
  } finally {
    restore();
  }
});

test("an open picker leaves a composition's Enter and Escape to the host", async () => {
  const user = userEvent.setup();
  const { keys, restore } = renderField();

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("@");
    await screen.findByRole("option", PLANNER_ROW);
    keys.fromField.length = 0;
    keys.fromWindow.length = 0;
    pressInputMethodKey(field, "Enter", COMPOSING);
    pressInputMethodKey(field, "Escape", COMPOSING);
    pressInputMethodKey(field, "Enter", KEY_CODE_229);
    expect(field.value).toBe("@");
    expect(screen.getByRole("option", PLANNER_ROW)).toBeInTheDocument();
    expect(keys.fromField).toEqual(["Enter", "Escape", "Enter"]);
    expect(keys.fromWindow).toEqual(["Enter", "Escape", "Enter"]);
  } finally {
    restore();
  }
});

test("a closed picker leaves every key to the host", async () => {
  const user = userEvent.setup();
  const { keys, restore } = renderField();

  try {
    const field = screen.getByRole("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("hello");
    keys.fromField.length = 0;
    keys.fromWindow.length = 0;
    await user.keyboard("{ArrowDown}{ArrowUp}{Enter}{Escape}");
    expect(keys.fromField).toEqual(["ArrowDown", "ArrowUp", "Enter", "Escape"]);
    expect(keys.fromWindow).toEqual(["ArrowDown", "ArrowUp", "Enter", "Escape"]);
  } finally {
    restore();
  }
});

test("a field whose doors leave out issues opens nothing at #, and its [[ still finds an issue", async () => {
  const user = userEvent.setup();
  const relay: SearchResult = {
    href: "/issues/CORE-2",
    id: "CORE-2",
    kind: "issue",
    owner: { key: "CORE-2", kind: "issue", status: "open", title: "Relay drops a reply" },
    rank: 0.1,
    snippet: "The relay drops a reply",
  };
  const { keys, restore, search } = renderField(undefined, false, undefined, "", {
    doors: ["all", "parties"],
    hits: [relay],
  });

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("#CORE");
    expect(screen.queryByTestId("ref-picker")).not.toBeInTheDocument();
    keys.fromField.length = 0;
    await user.keyboard("{Enter}");
    expect(keys.fromField).toEqual(["Enter"]);
    await waitFor(() => expect(field.value).toBe("#CORE\n"));

    await user.paste("[[Relay");
    await screen.findByRole("option", { name: /Relay drops a reply/ });
    expect(search.mock.calls.map((call) => call[0])).not.toContain("CORE");
    expect(search.mock.calls.some((call) => call[1]?.kind?.includes("issue"))).toBe(true);
  } finally {
    restore();
  }
});

test("Enter takes the highlighted row into the draft at the caret", async () => {
  const user = userEvent.setup();
  const { restore } = renderField();

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("ask @");
    await screen.findByRole("option", PLANNER_ROW);
    await user.keyboard("{ArrowDown}{ArrowUp}{Enter}");
    await waitFor(() =>
      expect(field.value).toBe("ask [@Planner](dispatch://agent/planner-session)")
    );
  } finally {
    restore();
  }
});

test("a pick replaces the trigger and leaves the text after the caret", async () => {
  const user = userEvent.setup();
  const { restore } = renderField(dispatchWritingBox("decisions-change", "comment"));

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("tail");
    field.setSelectionRange(0, 0);
    await user.paste("@");
    await screen.findByRole("option", PLANNER_ROW);
    await user.keyboard("{ArrowDown}{ArrowUp}{Enter}");
    await waitFor(() =>
      expect(field.value).toBe("[@Planner](dispatch://agent/planner-session)tail")
    );
  } finally {
    restore();
  }
});

test("the caret inside a written mention opens no list, and Enter is the host's", async () => {
  const user = userEvent.setup();
  const { keys, restore } = renderField();
  const mention = "[@Planner](dispatch://agent/planner-session)";

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste(mention);
    await user.keyboard("{ArrowLeft}".repeat(mention.length - "[@Plan".length));
    expect(field.selectionStart).toBe("[@Plan".length);
    expect(screen.queryByTestId("ref-picker")).not.toBeInTheDocument();

    keys.fromField.length = 0;
    await user.keyboard("{Enter}");
    expect(keys.fromField).toEqual(["Enter"]);
    await waitFor(() => expect(field.value).toBe("[@Plan\nner](dispatch://agent/planner-session)"));
  } finally {
    restore();
  }
});

test("Shift+Enter at the end of a list item adds a plain line where Enter is the newline key", async () => {
  const user = userEvent.setup();
  const { restore } = renderField();

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("- One");
    await user.keyboard("{Shift>}{Enter}{/Shift}");
    await waitFor(() => expect(field.value).toBe("- One\n"));
    expect(field.selectionStart).toBe("- One\n".length);
  } finally {
    restore();
  }
});

test("a door opens in a link's address, and a party picked there is its bare address", async () => {
  const user = userEvent.setup();
  const { restore } = renderField();

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("[the plan](@");
    await screen.findByRole("option", PLANNER_ROW);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(field.value).toBe("[the plan](dispatch://agent/planner-session"));
  } finally {
    restore();
  }
});

test("a key typed straight after a pick in the middle of a draft lands right after the mention, and the keys after it follow in the order typed", async () => {
  const user = userEvent.setup({ delay: null });
  const { restore } = renderField();
  const typed = "Hello [@Planner](dispatch://agent/planner-session) my";

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste(" world");
    field.setSelectionRange(0, 0);
    await user.paste("Hello @");
    await screen.findByRole("option", PLANNER_ROW);
    await user.keyboard("{Enter} my");
    expect(field.value).toBe(`${typed} world`);
    expect(field.selectionStart).toBe(typed.length);
    expect(field.selectionEnd).toBe(typed.length);
  } finally {
    restore();
  }
});

test.each(COLUMN_PLACES)(
  "the caret a pick owes the box drawn %s takes the focus and stands in view, scrolling only where it was out of it",
  async (_place, at) => {
    const user = userEvent.setup({ delay: null });
    const { container, restore } = renderField();
    container.setAttribute("data-inbox-pane-scroller", "");
    const moves = watchMoves();
    try {
      const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
      await user.click(field);
      await user.paste("Hello @");
      await screen.findByRole("option", PLANNER_ROW);
      const column = layOutColumn(container, at);
      try {
        await user.keyboard("{Enter}");
        expect(field.value).toBe("Hello [@Planner](dispatch://agent/planner-session)");
        expect(field).toHaveFocus();
        expect(column.landing(field)).toEqual(landingFrom(at));
        expect(moves.focused.filter(({ target }) => target === field).at(-1)?.options).toEqual({
          preventScroll: true,
        });
      } finally {
        column.restore();
      }
    } finally {
      moves.restore();
      restore();
    }
  }
);

test("outside the reading column the caret a pick owes the box takes the focus by the engine's own focus, writing no scroll", async () => {
  const user = userEvent.setup({ delay: null });
  const { container, restore } = renderField();
  const moves = watchMoves();
  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("Hello @");
    await screen.findByRole("option", PLANNER_ROW);
    const column = layOutColumn(container, BELOW_VIEW_AT);
    try {
      const from = moves.focused.length;
      await user.keyboard("{Enter}");
      const drawn = "Hello [@Planner](dispatch://agent/planner-session)";
      expect(field.value).toBe(drawn);
      expect(field).toHaveFocus();
      expect([field.selectionStart, field.selectionEnd]).toEqual([drawn.length, drawn.length]);
      expect(
        moves.focused
          .slice(from)
          .filter(({ target }) => target === field)
          .map(({ options }) => options)
      ).toEqual([undefined]);
      expect(column.landing(field).scrolled).toBe(false);
    } finally {
      column.restore();
    }
  } finally {
    moves.restore();
    restore();
  }
});

test("a press elsewhere before the host draws the pick's text keeps the focus and the caret where the reader put them", async () => {
  const user = userEvent.setup();
  const held: HeldWrites = { holding: false };
  const { restore } = renderField(
    dispatchWritingBox("conversation-composer", "comment"),
    false,
    held
  );

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    const elsewhere = screen.getByRole<HTMLInputElement>("textbox", { name: "Elsewhere" });
    await user.click(field);
    await user.paste(" world");
    field.setSelectionRange(0, 0);
    await user.paste("Hello @");
    await screen.findByRole("option", PLANNER_ROW);
    held.holding = true;
    await user.keyboard("{Enter}");
    expect(field.value).toBe("Hello @ world");
    await user.pointer({ keys: "[MouseLeft]", offset: 2, target: elsewhere });
    act(() => held.draw?.());
    expect(field.value).toBe("Hello [@Planner](dispatch://agent/planner-session) world");
    expect(elsewhere).toHaveFocus();
    expect(elsewhere.selectionStart).toBe(2);
    expect(elsewhere.selectionEnd).toBe(2);
  } finally {
    restore();
  }
});

test("with no reader act, a pick places the caret right after the mention", async () => {
  const user = userEvent.setup();
  const { restore } = renderField();
  const afterMention = "Hello [@Planner](dispatch://agent/planner-session)".length;

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste(" world");
    field.setSelectionRange(0, 0);
    await user.paste("Hello @");
    await screen.findByRole("option", PLANNER_ROW);
    await user.keyboard("{Enter}");
    expect(field.value).toBe("Hello [@Planner](dispatch://agent/planner-session) world");
    expect(field).toHaveFocus();
    expect(field.selectionStart).toBe(afterMention);
    expect(field.selectionEnd).toBe(afterMention);
  } finally {
    restore();
  }
});

async function nextFrame(): Promise<void> {
  await act(async () => {
    const { promise, resolve } = Promise.withResolvers<void>();
    requestAnimationFrame(() => resolve());
    await promise;
  });
}

test("an inline field refits when its own width changes, and grows where it stands when a scrollbar narrows it", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const host = renderField(dispatchWritingBox("margin-thread-reply", "comment"), true);
  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    let width = 300;
    const readAtHeights: string[] = [];
    const lines = () => Math.max(1, Math.ceil(field.value.length / Math.floor(width / 10)));
    const inner = () => Math.max(26, Number.parseFloat(field.style.height) || 0);
    Object.defineProperties(field, {
      clientHeight: { configurable: true, get: inner },
      clientWidth: { configurable: true, get: () => width - (26 * lines() > inner() ? 15 : 0) },
      offsetWidth: { configurable: true, get: () => width },
      scrollHeight: {
        configurable: true,
        get: () => {
          readAtHeights.push(field.style.height);
          return Math.max(26 * lines(), inner());
        },
      },
    });
    await user.click(field);
    await user.keyboard("x".repeat(30));
    expect(field.style.height).toBe("26px");
    readAtHeights.length = 0;
    await user.keyboard("x".repeat(5));
    expect(field.style.height).toBe("52px");
    expect(readAtHeights).not.toContain("auto");

    width = 600;
    await user.keyboard("y");
    expect(field.style.height).toBe("26px");
    width = 300;
    sizes.resize(field);
    expect(field.style.height).toBe("26px");
    await nextFrame();
    expect(field.style.height).toBe("52px");
    width = 600;
    act(() => {
      window.dispatchEvent(new Event("resize"));
    });
    expect(field.style.height).toBe("26px");
  } finally {
    host.restore();
    sizes.restore();
  }
});

function lineGeometry(): { readAtHeights: string[]; restore: () => void } {
  const prototype = HTMLTextAreaElement.prototype;
  const before = {
    clientHeight: Object.getOwnPropertyDescriptor(prototype, "clientHeight"),
    scrollHeight: Object.getOwnPropertyDescriptor(prototype, "scrollHeight"),
  };
  const readAtHeights: string[] = [];
  Object.defineProperties(prototype, {
    clientHeight: {
      configurable: true,
      get(this: HTMLTextAreaElement) {
        return Math.max(26, Number.parseFloat(this.style.height) || 0);
      },
    },
    scrollHeight: {
      configurable: true,
      get(this: HTMLTextAreaElement) {
        readAtHeights.push(this.style.height);
        const lines = this.value
          .split("\n")
          .reduce((count, line) => count + Math.max(1, Math.ceil(line.length / 30)), 0);
        return Math.max(26 * lines, this.clientHeight);
      },
    },
  });
  return {
    readAtHeights,
    restore: () => {
      for (const name of ["clientHeight", "scrollHeight"] as const) {
        const descriptor = before[name];
        if (descriptor === undefined) Reflect.deleteProperty(prototype, name);
        else Object.defineProperty(prototype, name, descriptor);
      }
    },
  };
}

test("an inline field shrinks when a paste over a selection lengthens its text but takes away its line breaks", async () => {
  const user = userEvent.setup();
  const geometry = lineGeometry();
  const host = renderField(
    dispatchWritingBox("margin-thread-reply", "comment"),
    true,
    undefined,
    "a\nb\nc\nd"
  );
  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    expect(field.style.height).toBe("104px");
    await user.click(field);
    field.setSelectionRange(1, 6);
    await user.paste("bbbbbb");
    expect(field.value).toBe("abbbbbbd");
    expect(field.style.height).toBe("26px");
  } finally {
    host.restore();
    geometry.restore();
  }
});

test("an inline field is fitted to a draft it mounts with, and grows and shrinks from there as typed", async () => {
  const user = userEvent.setup();
  const prototype = HTMLTextAreaElement.prototype;
  const before = {
    clientHeight: Object.getOwnPropertyDescriptor(prototype, "clientHeight"),
    scrollHeight: Object.getOwnPropertyDescriptor(prototype, "scrollHeight"),
  };
  Object.defineProperties(prototype, {
    clientHeight: {
      configurable: true,
      get(this: HTMLTextAreaElement) {
        return Math.max(26, Number.parseFloat(this.style.height) || 0);
      },
    },
    scrollHeight: {
      configurable: true,
      get(this: HTMLTextAreaElement) {
        return Math.max(26 * Math.max(1, Math.ceil(this.value.length / 30)), this.clientHeight);
      },
    },
  });
  const draft = "x".repeat(45);
  const host = renderField(
    dispatchWritingBox("margin-thread-reply", "comment"),
    true,
    undefined,
    draft
  );
  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    expect(field.value).toBe(draft);
    expect(field.style.height).toBe("52px");
    await user.click(field);
    field.setSelectionRange(draft.length, draft.length);
    await user.keyboard("{Backspace}".repeat(20));
    expect(field.value).toBe("x".repeat(25));
    expect(field.style.height).toBe("26px");
    await user.keyboard("y".repeat(40));
    expect(field.style.height).toBe("78px");
  } finally {
    host.restore();
    for (const name of ["clientHeight", "scrollHeight"] as const) {
      const descriptor = before[name];
      if (descriptor === undefined) Reflect.deleteProperty(prototype, name);
      else Object.defineProperty(prototype, name, descriptor);
    }
  }
});

function borderTextareas(): () => void {
  const sheet = document.createElement("style");
  sheet.textContent =
    "textarea { box-sizing: border-box; border-top: 1px solid black; border-bottom: 1px solid black; }";
  document.head.append(sheet);
  return () => sheet.remove();
}

test("a fitted inline field holds its borders, so it never scrolls, as restored, typed, pasted and deleted", async () => {
  const user = userEvent.setup();
  const unborder = borderTextareas();
  const prototype = HTMLTextAreaElement.prototype;
  const before = {
    clientHeight: Object.getOwnPropertyDescriptor(prototype, "clientHeight"),
    scrollHeight: Object.getOwnPropertyDescriptor(prototype, "scrollHeight"),
  };
  Object.defineProperties(prototype, {
    clientHeight: {
      configurable: true,
      get(this: HTMLTextAreaElement) {
        return Math.max(26, (Number.parseFloat(this.style.height) || 0) - 2);
      },
    },
    scrollHeight: {
      configurable: true,
      get(this: HTMLTextAreaElement) {
        return Math.max(26 * Math.max(1, Math.ceil(this.value.length / 30)), this.clientHeight);
      },
    },
  });
  const host = renderField(
    dispatchWritingBox("margin-thread-reply", "comment"),
    true,
    undefined,
    "x".repeat(45)
  );
  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    const fits = () => [field.style.height, field.scrollHeight - field.clientHeight];
    expect(fits()).toEqual(["54px", 0]);
    await user.click(field);
    field.setSelectionRange(field.value.length, field.value.length);
    await user.keyboard("y".repeat(30));
    expect(fits()).toEqual(["80px", 0]);
    await user.paste("z".repeat(30));
    expect(fits()).toEqual(["106px", 0]);
    await user.keyboard("{Backspace}".repeat(80));
    expect(field.value).toBe("x".repeat(25));
    expect(fits()).toEqual(["28px", 0]);
  } finally {
    host.restore();
    unborder();
    for (const name of ["clientHeight", "scrollHeight"] as const) {
      const descriptor = before[name];
      if (descriptor === undefined) Reflect.deleteProperty(prototype, name);
      else Object.defineProperty(prototype, name, descriptor);
    }
  }
});

function renderLookLine(body = "", border = 0) {
  let width = 300;
  let face = 1;
  const readAtHeights: string[] = [];
  const size = (handle: MentionFieldHandle | null) => {
    const node = handle?.textarea();
    if (node === undefined || node === null) return;
    Object.defineProperties(node, {
      clientHeight: {
        configurable: true,
        get: () => Math.max(26, (Number.parseFloat(node.style.height) || 0) - 2 * border),
      },
      clientWidth: { configurable: true, get: () => width },
      offsetWidth: { configurable: true, get: () => width },
      scrollHeight: {
        configurable: true,
        get: () => {
          readAtHeights.push(node.style.height);
          const columns = Math.max(1, Math.floor(width / (10 * face)));
          const lines = node.value
            .split("\n")
            .reduce((count, line) => count + Math.max(1, Math.ceil(line.length / columns)), 0);
          return Math.max(26 * lines, node.clientHeight);
        },
      },
    });
  };
  const line = (text: string) => (
    <MemoryRouter>
      <MentionField
        body={text}
        fieldRef={size}
        label="Comment"
        look={pageComposer.field}
        onChange={() => undefined}
        writing={dispatchWritingBox("conversation-composer", "comment")}
      />
    </MemoryRouter>
  );
  const view = renderWithQueries(line(body));
  return {
    field: within(view.container).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }),
    readAtHeights,
    rerender: (text: string) => view.rerender(line(text)),
    setFace: (next: number) => {
      face = next;
    },
    setWidth: (next: number) => {
      width = next;
    },
    unmount: view.unmount,
  };
}

function stubFonts(): { fonts: EventTarget; restore: () => void } {
  const fonts = new EventTarget();
  Object.defineProperty(document, "fonts", { configurable: true, value: fonts });
  return { fonts, restore: () => Reflect.deleteProperty(document, "fonts") };
}

test("a fitted box is fitted again when the page's typeface arrives, inline and in a host's look", () => {
  const { fonts, restore } = stubFonts();
  const prototype = HTMLTextAreaElement.prototype;
  const before = {
    clientHeight: Object.getOwnPropertyDescriptor(prototype, "clientHeight"),
    scrollHeight: Object.getOwnPropertyDescriptor(prototype, "scrollHeight"),
  };
  let perLine = 30;
  Object.defineProperties(prototype, {
    clientHeight: {
      configurable: true,
      get(this: HTMLTextAreaElement) {
        return Math.max(26, Number.parseFloat(this.style.height) || 0);
      },
    },
    scrollHeight: {
      configurable: true,
      get(this: HTMLTextAreaElement) {
        const lines = Math.max(1, Math.ceil(this.value.length / perLine));
        return Math.max(26 * lines, this.clientHeight);
      },
    },
  });
  try {
    const host = renderField(
      dispatchWritingBox("margin-thread-reply", "comment"),
      true,
      undefined,
      "x".repeat(55)
    );
    try {
      const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
      expect(field.style.height).toBe("52px");
      perLine = 25;
      act(() => {
        fonts.dispatchEvent(new Event("loadingdone"));
      });
      expect([field.style.height, field.scrollHeight - field.clientHeight]).toEqual(["78px", 0]);
    } finally {
      host.restore();
    }

    const line = renderLookLine("x".repeat(55));
    try {
      expect(line.field.style.height).toBe("52px");
      line.setFace(1.2);
      act(() => {
        fonts.dispatchEvent(new Event("loadingdone"));
      });
      expect(line.field.style.height).toBe("78px");
    } finally {
      line.unmount();
    }
  } finally {
    restore();
    for (const name of ["clientHeight", "scrollHeight"] as const) {
      const descriptor = before[name];
      if (descriptor === undefined) Reflect.deleteProperty(prototype, name);
      else Object.defineProperty(prototype, name, descriptor);
    }
  }
});
