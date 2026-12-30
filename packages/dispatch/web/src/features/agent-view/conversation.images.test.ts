import { describe, expect, test } from "bun:test";
import type { AgentStreamFrame } from "@legion/contracts";
import type { AgentStreamImage } from "@legion/contracts/agent-stream";

import {
  AGENT_EVENT_PART,
  AGENT_IMAGES_PART,
  applyFrames,
  EMPTY_CONVERSATION,
  mergeHistory,
  mergeReplay,
  type ToolThreadPart,
  toThreadMessages,
} from "./conversation";

const A = "dispatch://agent/s1/artifact/a-png@v1";
const B = "dispatch://agent/s1/artifact/b-png@v2";
const TWO_PICTURES = `Look at ![a.png](${A}) and ![b.png](${B})`;

function picture(cursor: string): AgentStreamImage {
  return { bytes: 68, cursor, mimeType: "image/png" };
}

function userTurn(
  texts: readonly string[],
  images?: readonly AgentStreamImage[],
  imagesOmitted?: number,
  sentThroughDispatch = true
): Extract<AgentStreamFrame, { kind: "message" }> {
  return {
    kind: "message",
    message: {
      at: 10,
      ...(sentThroughDispatch ? { dispatchMessageId: "m-10" } : {}),
      id: "u10",
      ...(images === undefined ? {} : { images }),
      ...(imagesOmitted === undefined ? {} : { imagesOmitted }),
      parts: texts.map((text) => ({ text, type: "text" as const })),
      role: "user",
      streaming: false,
    },
    seq: 2,
    v: 1,
  };
}

const toolCall: AgentStreamFrame = {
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
};

function toolResult(
  output: string,
  images: readonly AgentStreamImage[]
): Extract<AgentStreamFrame, { kind: "tool-result" }> {
  return {
    kind: "tool-result",
    result: { at: 21, images, isError: false, output, toolCallId: "call-1", toolName: "read" },
    seq: 4,
    v: 1,
  };
}

function contentOf(frames: readonly AgentStreamFrame[], id: string) {
  const message = toThreadMessages(applyFrames(EMPTY_CONVERSATION, frames)).find(
    (candidate) => candidate.id === id
  );
  if (message === undefined || typeof message.content === "string") {
    throw new Error(`Expected message ${id} with parts`);
  }
  return message.content;
}

const text = (value: string) => ({ text: value, type: "text" as const });
const picturePart = (images: readonly AgentStreamImage[], omitted?: number, row = "u10") => ({
  data: { images, ...(omitted === undefined ? {} : { omitted }), row },
  name: AGENT_IMAGES_PART,
  type: "data" as const,
});

describe("pictures a person sent through Dispatch", () => {
  test("a person turn whose every picture Dispatch delivered draws them from its text alone", () => {
    expect(
      contentOf(
        [userTurn([TWO_PICTURES, "[image]", "[image]"], [picture("p1"), picture("p2")])],
        "u10"
      )
    ).toEqual([text(TWO_PICTURES)]);
  });

  test("a turn that names one picture twice, delivered once, draws it from its text alone", () => {
    const twice = `![a.png](${A}) and again ![a.png](${A})`;
    expect(contentOf([userTurn([twice, "[image]"], [picture("p1")])], "u10")).toEqual([
      text(twice),
    ]);
  });

  test("a card whose pictures Dispatch delivered draws them from its text alone", () => {
    const card = `${TWO_PICTURES}\n\nPictures:\n- image 1: ${A} (a.png, image/png, 68 bytes)\n- image 2: ${B} (b.png, image/png, 68 bytes)`;
    expect(
      contentOf([userTurn([card, "[image]", "[image]"], [picture("p1"), picture("p2")])], "u10")
    ).toEqual([text(card)]);
  });

  test("a turn whose delivered pictures are partly not shown says nothing of them", () => {
    expect(
      contentOf([userTurn([TWO_PICTURES, "[image]", "[image]"], [picture("p1")], 1)], "u10")
    ).toEqual([text(TWO_PICTURES)]);
  });

  test("a turn that delivered fewer pictures than its text names still draws each listed one", () => {
    expect(contentOf([userTurn([TWO_PICTURES, "[image]"], [picture("p1")])], "u10")).toEqual([
      text(TWO_PICTURES),
      picturePart([picture("p1")]),
    ]);
  });

  test("a pasted picture with no Dispatch address is drawn", () => {
    expect(
      contentOf([userTurn(["Here is the screen.", "[image]"], [picture("p1")])], "u10")
    ).toEqual([text("Here is the screen."), picturePart([picture("p1")])]);
  });

  test("a picture address written as code, with a pasted picture beside it, draws the pasted one", () => {
    const asCode = `Write \`![a.png](${A})\` in the body.`;
    expect(contentOf([userTurn([asCode, "[image]"], [picture("p1")])], "u10")).toEqual([
      text(asCode),
      picturePart([picture("p1")]),
    ]);
    const fenced = `\`\`\`md\n![a.png](${A})\n\`\`\``;
    expect(contentOf([userTurn([fenced, "[image]"], [picture("p1")])], "u10")).toEqual([
      text(fenced),
      picturePart([picture("p1")]),
    ]);
  });
});

describe("the [image] texts that give way to pictures", () => {
  test("a message keeps an earlier [image] text and drops its last ones", () => {
    expect(
      contentOf([userTurn(["[image]", "Here is the screen.", "[image]"], [picture("p1")])], "u10")
    ).toEqual([text("[image]"), text("Here is the screen."), picturePart([picture("p1")])]);
  });

  test("a tool result keeps an earlier [image] line and drops its last ones", () => {
    const [call] = contentOf(
      [toolCall, toolResult("[image]\nRead image file [image/png]\n[image]", [picture("t1")])],
      "a20"
    ) as ToolThreadPart[];
    expect(call?.result).toBe("[image]\nRead image file [image/png]");
    expect(call?.images).toEqual({ images: [picture("t1")], row: "call-1" });
  });
});

describe("a known row read again", () => {
  const known = applyFrames(EMPTY_CONVERSATION, [
    userTurn(["Here is the screen.", "[image]"], [picture("old")]),
    toolCall,
    toolResult("Read image file [image/png]\n[image]", [picture("old-t")]),
  ]);
  const again = [
    userTurn(["Here is the screen.", "[image]"], [picture("new")]),
    toolCall,
    toolResult("Read image file [image/png]\n[image]", [picture("new-t")]),
  ];

  test("an earlier page gives a known message and tool result their new picture cursors", () => {
    const merged = mergeHistory(known, again);
    expect(merged.messages.find(({ id }) => id === "u10")?.images).toEqual([picture("new")]);
    expect(merged.results["call-1"]?.images).toEqual([picture("new-t")]);
  });

  test("a replay at the same seq gives a known message and tool result their new picture cursors", () => {
    const merged = mergeReplay(known, again);
    expect(merged.messages.find(({ id }) => id === "u10")?.images).toEqual([picture("new")]);
    expect(merged.results["call-1"]?.images).toEqual([picture("new-t")]);
  });

  test("a copy that lists no pictures, or the same ones, changes nothing", () => {
    expect(mergeHistory(known, [userTurn(["Here is the screen.", "[image]"])])).toBe(known);
    expect(
      mergeHistory(known, [userTurn(["Here is the screen.", "[image]"], [picture("old")])])
    ).toBe(known);
    expect(mergeReplay(known, [userTurn(["Here is the screen.", "[image]"])])).toBe(known);
  });
});

describe("a row outside a message", () => {
  function eventTurn(
    texts: readonly string[],
    images?: readonly AgentStreamImage[],
    imagesOmitted?: number
  ): Extract<AgentStreamFrame, { kind: "message" }> {
    return {
      kind: "message",
      message: {
        at: 30,
        id: "e:omp:1",
        ...(images === undefined ? {} : { images }),
        ...(imagesOmitted === undefined ? {} : { imagesOmitted }),
        parts: texts.map((text) => ({ text, type: "text" as const })),
        role: "user",
        streaming: false,
      },
      seq: 5,
      v: 1,
    };
  }

  test("a shell command's output draws its picture in place of the [image] text", () => {
    expect(
      contentOf([eventTurn(["!shot", "Opened shot.png", "[image]"], [picture("e1")])], "e:omp:1")
    ).toEqual([
      {
        data: { body: "Opened shot.png", code: false, source: "!shot" },
        name: AGENT_EVENT_PART,
        type: "data",
      },
      picturePart([picture("e1")], undefined, "e:omp:1"),
    ]);
  });

  test("a row that lists no picture keeps every line of its body", () => {
    expect(contentOf([eventTurn(["!shot", "Opened shot.png", "[image]"])], "e:omp:1")).toEqual([
      {
        data: { body: "Opened shot.png\n[image]", code: false, source: "!shot" },
        name: AGENT_EVENT_PART,
        type: "data",
      },
    ]);
  });

  test("a row whose picture the session cannot send says how many it does not show", () => {
    expect(contentOf([eventTurn(["!shot", "Opened shot.png"], [], 1)], "e:omp:1")).toEqual([
      {
        data: { body: "Opened shot.png", code: false, source: "!shot" },
        name: AGENT_EVENT_PART,
        type: "data",
      },
      picturePart([], 1, "e:omp:1"),
    ]);
  });
});

describe("a replay older than the row the page holds", () => {
  test("it leaves the row's picture cursors as they are", () => {
    const known = applyFrames(EMPTY_CONVERSATION, [
      userTurn(["Here is the screen.", "[image]"], [picture("new")]),
      toolCall,
      toolResult("Read image file [image/png]\n[image]", [picture("new-t")]),
    ]);
    const older: AgentStreamFrame[] = [
      { ...userTurn(["Here is the screen.", "[image]"], [picture("old")]), seq: 1 },
      { ...toolResult("Read image file [image/png]\n[image]", [picture("old-t")]), seq: 3 },
    ];
    const merged = mergeReplay(known, older);
    expect(merged.messages.find(({ id }) => id === "u10")?.images).toEqual([picture("new")]);
    expect(merged.results["call-1"]?.images).toEqual([picture("new-t")]);
  });
});

describe("an escaped picture address", () => {
  test("it is not a picture Dispatch delivered, so the pasted picture is drawn", () => {
    const escaped = `Write \\![a.png](${A}) to name it.`;
    expect(contentOf([userTurn([escaped, "[image]"], [picture("p1")])], "u10")).toEqual([
      text(escaped),
      picturePart([picture("p1")]),
    ]);
  });
});

describe("a message the session took, not Dispatch", () => {
  test("a picture address in its words does not stand for the picture it lists", () => {
    const words = `Compare ![before](${A}) with the screen I took.`;
    expect(
      contentOf([userTurn([words, "[image]"], [picture("p1")], undefined, false)], "u10")
    ).toEqual([text(words), picturePart([picture("p1")])]);
  });
});

describe("a card Dispatch delivered", () => {
  test("its words draw the picture, and no [image] line is left behind", () => {
    const body = `Look ![shot](${A})`;
    const card = {
      kind: "message",
      message: {
        at: 20,
        dispatchMessageId: "m-card",
        id: "c20:delivery",
        images: [picture("c1")],
        parts: [
          { text: body, type: "text" },
          { text: "[image]", type: "text" },
        ],
        role: "user",
        sender: "Architect · CORE-1",
        streaming: false,
      },
      seq: 7,
      v: 1,
    } as unknown as AgentStreamFrame;
    expect(contentOf([card], "c20:delivery")).toEqual([
      {
        data: { body, code: false, source: "Envoy message from Architect · CORE-1:" },
        name: AGENT_EVENT_PART,
        type: "data",
      },
    ]);
  });
});
