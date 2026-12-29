import { afterAll, afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import {
  AssistantRuntimeProvider,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type { AgentStreamFrame } from "@legion/contracts";
import { act, cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import { NO_SESSION_SENDS } from "../conversation/useSessionSends";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentThread } from "./AgentThread";
import { applyFrames, EMPTY_CONVERSATION, toThreadMessages } from "./conversation";
import { type KeyedMessage, turnKey } from "./dispatch-marks";

const naturalWidth = Object.getOwnPropertyDescriptor(HTMLImageElement.prototype, "naturalWidth");

beforeAll(async () => {
  await warmMarkdownRenderer();
  Object.defineProperty(HTMLImageElement.prototype, "naturalWidth", {
    configurable: true,
    get: () => 1,
  });
});

afterAll(() => {
  if (naturalWidth !== undefined) {
    Object.defineProperty(HTMLImageElement.prototype, "naturalWidth", naturalWidth);
  }
});

const SESSION = "session-1";
const PNG =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==";
const PNG_BYTES = Uint8Array.from(atob(PNG), (char) => char.charCodeAt(0));

function Harness({ messages }: { messages: KeyedMessage[] }): ReactNode {
  const runtime = useExternalStoreRuntime({
    convertMessage: (message: ThreadMessageLike) => message,
    isRunning: false,
    messages,
    onNew: async () => undefined,
  });
  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <AgentThread
        commands={undefined}
        composer={runtime.thread.composer}
        contentIds={messages.map((message) => turnKey(message.metadata?.custom ?? {}, message.id))}
        empty="Nothing yet."
        front
        held={false}
        initialPlace={null}
        modes={["steer"]}
        notice={undefined}
        onPickMode={() => {}}
        onPlace={() => {}}
        ownSendCount={0}
        placeholder="Message the session…"
        replayCount={0}
        resetKey={SESSION}
        sends={NO_SESSION_SENDS}
        sessionId={SESSION}
      />
    </AssistantRuntimeProvider>
  );
}

function thread(frames: readonly unknown[]): KeyedMessage[] {
  return toThreadMessages(applyFrames(EMPTY_CONVERSATION, frames as AgentStreamFrame[]));
}

const piece = (data: string, next?: string) =>
  ({
    frames: [],
    image: { data, ...(next === undefined ? {} : { next }) },
    kind: "history",
    session_id: SESSION,
    v: 1,
  }) as never;

function userImages(images: unknown, imagesOmitted?: number, placeholders = 1) {
  return {
    kind: "message",
    message: {
      at: 10,
      id: "u10",
      images,
      ...(imagesOmitted === undefined ? {} : { imagesOmitted }),
      parts: [
        { text: "Here is the screen.", type: "text" },
        ...Array.from({ length: placeholders }, () => ({ text: "[image]", type: "text" })),
      ],
      role: "user",
      streaming: false,
    },
    seq: 2,
    v: 1,
  };
}

const shownPng = { bytes: PNG_BYTES.length, cursor: "pic-1", mimeType: "image/png" };

function servePieces() {
  return spyOn(api, "getAgentStreamHistory").mockImplementation(async (_session, before) =>
    before === "pic-1" ? piece(PNG.slice(0, 48), "pic-2") : piece(PNG.slice(48))
  );
}

afterEach(cleanup);

test("a person's picture shows in their message from its pieces, in place of its [image] text", async () => {
  const read = servePieces();
  const made = spyOn(URL, "createObjectURL");
  try {
    render(<Harness messages={thread([userImages([shownPng])])} />);
    const message = screen.getByTestId("agent-message-user");
    const picture = await within(message).findByRole("img", {
      name: `PNG from the conversation, ${PNG_BYTES.length} B`,
    });
    expect(picture.getAttribute("src")).toStartWith("blob:");
    expect(message).toHaveTextContent("Here is the screen.");
    expect(message).not.toHaveTextContent("[image]");
    expect(read.mock.calls.map(([session, before]) => [session, before])).toEqual([
      [SESSION, "pic-1"],
      [SESSION, "pic-2"],
    ]);
    const blob = made.mock.calls.at(-1)?.[0];
    if (!(blob instanceof Blob)) throw new Error("Expected the picture's bytes as a Blob");
    expect(blob.type).toBe("image/png");
    expect(new Uint8Array(await blob.arrayBuffer())).toEqual(PNG_BYTES);
  } finally {
    read.mockRestore();
    made.mockRestore();
  }
});

function eventImages(images: unknown) {
  return {
    kind: "message",
    message: {
      at: 30,
      id: "e:omp:1",
      images,
      parts: [
        { text: "!shot", type: "text" },
        { text: "Opened shot.png", type: "text" },
        { text: "[image]", type: "text" },
      ],
      role: "user",
      streaming: false,
    },
    seq: 5,
    v: 1,
  };
}

test("a picture of a row outside a message shows in that row, in place of its [image] text", async () => {
  const read = servePieces();
  try {
    render(<Harness messages={thread([eventImages([shownPng])])} />);
    const row = screen.getByTestId("agent-message-event");
    const picture = await within(row).findByRole("img", {
      name: `PNG from the conversation, ${PNG_BYTES.length} B`,
    });
    expect(picture.getAttribute("src")).toStartWith("blob:");
    expect(row).toHaveTextContent("Opened shot.png");
    expect(row).not.toHaveTextContent("[image]");
  } finally {
    read.mockRestore();
  }
});

function pictureAddress(node: HTMLElement): string {
  const src = node.getAttribute("src");
  if (src === null) throw new Error("The picture has no address");
  return src;
}

test("a picture's object URL is revoked when its bytes change and when it leaves the page", async () => {
  const read = servePieces();
  const revoked = spyOn(URL, "revokeObjectURL");
  const name = `PNG from the conversation, ${PNG_BYTES.length} B`;
  try {
    const view = render(<Harness messages={thread([userImages([shownPng])])} />);
    const first = pictureAddress(await screen.findByRole("img", { name }));
    view.rerender(<Harness messages={thread([userImages([{ ...shownPng, cursor: "pic-3" }])])} />);
    const second = await waitFor(() => {
      const src = pictureAddress(screen.getByRole("img", { name }));
      if (src === first) throw new Error("The picture still shows its first bytes");
      return src;
    });
    expect(revoked.mock.calls.map(([url]) => url)).toEqual([first]);
    view.unmount();
    expect(revoked.mock.calls.map(([url]) => url)).toEqual([first, second]);
  } finally {
    read.mockRestore();
    revoked.mockRestore();
  }
});

test("a picture shown once is not read again when the page refreshes its reads", async () => {
  const read = servePieces();
  try {
    const { client } = render(<Harness messages={thread([userImages([shownPng])])} />);
    await screen.findByRole("img", { name: `PNG from the conversation, ${PNG_BYTES.length} B` });
    expect(read).toHaveBeenCalledTimes(2);
    await act(async () => {
      await client.invalidateQueries();
    });
    await afterFrameAndTasks();
    expect(read).toHaveBeenCalledTimes(2);
  } finally {
    read.mockRestore();
  }
});

test("a picture whose read failed is read again when the person asks", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getAgentStreamHistory").mockRejectedValueOnce(new Error("no answer"));
  try {
    render(<Harness messages={thread([userImages([shownPng])])} />);
    const message = screen.getByTestId("agent-message-user");
    expect(await within(message).findByText("Could not load the image.")).toBeTruthy();
    read.mockImplementation(async (_session, before) =>
      before === "pic-1" ? piece(PNG.slice(0, 48), "pic-2") : piece(PNG.slice(48))
    );
    await user.click(within(message).getByRole("button", { name: "Try again" }));
    expect(
      await within(message).findByRole("img", {
        name: `PNG from the conversation, ${PNG_BYTES.length} B`,
      })
    ).toBeTruthy();
  } finally {
    read.mockRestore();
  }
});

test("a picture whose bytes arrive but do not decode says so in words", async () => {
  const read = servePieces();
  Object.defineProperty(HTMLImageElement.prototype, "naturalWidth", {
    configurable: true,
    get: () => 0,
  });
  try {
    render(<Harness messages={thread([userImages([shownPng])])} />);
    const message = screen.getByTestId("agent-message-user");
    expect(await within(message).findByText("Could not load the image.")).toBeTruthy();
    expect(within(message).queryByRole("img")).toBeNull();
  } finally {
    Object.defineProperty(HTMLImageElement.prototype, "naturalWidth", {
      configurable: true,
      get: () => 1,
    });
    read.mockRestore();
  }
});

test("a picture of a type the view does not draw, or past the shown size, is named by type and size and not read", async () => {
  const read = servePieces();
  try {
    render(
      <Harness
        messages={thread([
          userImages(
            [
              { bytes: 2048, cursor: "svg-1", mimeType: "image/svg+xml" },
              { bytes: 3_750_001, cursor: "big-1", mimeType: "image/png" },
            ],
            undefined,
            2
          ),
        ])}
      />
    );
    const message = screen.getByTestId("agent-message-user");
    expect(await within(message).findByText("image/svg+xml · 2.0 KB")).toBeTruthy();
    expect(within(message).getByText("image/png · 3.6 MB")).toBeTruthy();
    expect(within(message).queryByRole("img")).toBeNull();
    await waitFor(() => expect(read).not.toHaveBeenCalled());
  } finally {
    read.mockRestore();
  }
});

test("a message says in words how many pictures it does not show and drops each one's [image] text", async () => {
  const read = servePieces();
  try {
    render(<Harness messages={thread([userImages([shownPng], 2, 3)])} />);
    const message = screen.getByTestId("agent-message-user");
    expect(within(message).getByText("2 images not shown")).toBeTruthy();
    expect(message).not.toHaveTextContent("[image]");
    expect(await within(message).findAllByRole("img")).toHaveLength(1);
  } finally {
    read.mockRestore();
  }
});

test("a message whose picture list is malformed keeps its [image] text and reads nothing", async () => {
  const read = servePieces();
  try {
    render(<Harness messages={thread([userImages([{ bytes: 4, cursor: 7, mimeType: "x" }])])} />);
    const message = screen.getByTestId("agent-message-user");
    expect(message).toHaveTextContent("[image]");
    expect(within(message).queryByRole("img")).toBeNull();
    await waitFor(() => expect(read).not.toHaveBeenCalled());
  } finally {
    read.mockRestore();
  }
});

test("an agent's reply shows its own picture under its text", async () => {
  const read = servePieces();
  try {
    render(
      <Harness
        messages={thread([
          {
            kind: "message",
            message: {
              at: 20,
              id: "a20",
              images: [shownPng],
              parts: [
                { text: "Here is the chart.", type: "text" },
                { text: "[image]", type: "text" },
              ],
              role: "assistant",
              streaming: false,
            },
            seq: 3,
            v: 1,
          },
        ])}
      />
    );
    const reply = screen.getByTestId("agent-message-assistant");
    expect(
      await within(reply).findByRole("img", {
        name: `PNG from the conversation, ${PNG_BYTES.length} B`,
      })
    ).toBeTruthy();
    expect(reply).toHaveTextContent("Here is the chart.");
  } finally {
    read.mockRestore();
  }
});

test("a command's row, drawn by its kind, shows its result's picture under its output when opened", async () => {
  const user = userEvent.setup();
  const read = servePieces();
  try {
    render(
      <Harness
        messages={thread([
          {
            kind: "message",
            message: {
              at: 20,
              id: "a20",
              parts: [
                {
                  argsText: '{"command":"shoot"}',
                  kind: "execute",
                  toolCallId: "call-1",
                  toolName: "bash",
                  type: "tool-call",
                  view: { command: "shoot --png", kind: "execute" },
                },
              ],
              role: "assistant",
              streaming: false,
            },
            seq: 3,
            v: 1,
          },
          {
            kind: "tool-result",
            result: {
              at: 21,
              images: [shownPng],
              isError: false,
              output: "Wrote shot.png\n[image]",
              status: "completed",
              toolCallId: "call-1",
              toolName: "bash",
            },
            seq: 4,
            v: 1,
          },
        ])}
      />
    );
    const row = screen.getByTestId("agent-tool-call");
    expect(row.dataset.kind).toBe("execute");
    expect(read).not.toHaveBeenCalled();
    await user.click(within(row).getByTestId("agent-tool-header"));
    expect(
      await within(row).findByRole("img", {
        name: `PNG from the conversation, ${PNG_BYTES.length} B`,
      })
    ).toBeTruthy();
    expect(within(row).getByTestId("agent-terminal-output").textContent).toBe("Wrote shot.png");
  } finally {
    read.mockRestore();
  }
});

test("a tool result's picture shows when its row is opened, in place of its [image] line", async () => {
  const user = userEvent.setup();
  const read = servePieces();
  try {
    render(
      <Harness
        messages={thread([
          {
            kind: "message",
            message: {
              at: 20,
              id: "a20",
              parts: [
                {
                  argsText: '{"path":"shot.png"}',
                  toolCallId: "call-1",
                  toolName: "read",
                  type: "tool-call",
                },
              ],
              role: "assistant",
              streaming: false,
            },
            seq: 3,
            v: 1,
          },
          {
            kind: "tool-result",
            result: {
              at: 21,
              images: [shownPng],
              isError: false,
              output: "Read image file [image/png]\n[image]",
              toolCallId: "call-1",
              toolName: "read",
            },
            seq: 4,
            v: 1,
          },
        ])}
      />
    );
    const row = screen.getByTestId("agent-tool-call");
    expect(read).not.toHaveBeenCalled();
    await user.click(within(row).getByRole("button"));
    expect(
      await within(row).findByRole("img", {
        name: `PNG from the conversation, ${PNG_BYTES.length} B`,
      })
    ).toBeTruthy();
    expect(within(row).getByTestId("agent-tool-result")).toHaveTextContent(
      "Read image file [image/png]"
    );
    expect(within(row).getByTestId("agent-tool-result").textContent?.trim()).toBe(
      "Read image file [image/png]"
    );
  } finally {
    read.mockRestore();
  }
});
