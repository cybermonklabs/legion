import { describe, expect, test } from "bun:test";
import {
  AGENT_STREAM_HISTORY_CURSOR_BYTES,
  AGENT_STREAM_LIMITS,
  type AgentStreamImage,
  readAgentStreamImagePiece,
  readAgentStreamImages,
  readAgentStreamImagesOmitted,
} from "./agent-stream";

const picture: AgentStreamImage = { bytes: 68, cursor: "~0:pic.sig", mimeType: "image/png" };

describe("an image listed on a message or a tool result", () => {
  test("reads a list of up to the image limit", () => {
    const list = Array.from({ length: AGENT_STREAM_LIMITS.images }, (_, index) => ({
      ...picture,
      cursor: `~0:${index}.sig`,
    }));
    expect(readAgentStreamImages(list)).toEqual(list);
    expect(readAgentStreamImages([...list, picture])).toBeUndefined();
  });

  test("refuses the whole list when one image lacks its type, size or cursor, or has a type past the type limit", () => {
    const longest = "i".repeat(AGENT_STREAM_LIMITS.imageTypeChars);
    expect(readAgentStreamImages([{ ...picture, mimeType: longest }])).toHaveLength(1);
    for (const broken of [
      { ...picture, mimeType: "" },
      { ...picture, mimeType: `${longest}g` },
      { ...picture, bytes: -1 },
      { ...picture, bytes: 1.5 },
      { ...picture, cursor: "" },
      { ...picture, cursor: "c".repeat(AGENT_STREAM_HISTORY_CURSOR_BYTES + 1) },
      { bytes: 68, mimeType: "image/png" },
      "image",
    ]) {
      expect(readAgentStreamImages([picture, broken])).toBeUndefined();
    }
    expect(readAgentStreamImages(picture)).toBeUndefined();
  });

  test("reads a count of images left out only as a whole number above zero", () => {
    expect(readAgentStreamImagesOmitted(3)).toBe(3);
    for (const count of [0, -1, 1.5, "3", undefined]) {
      expect(readAgentStreamImagesOmitted(count)).toBeUndefined();
    }
  });
});

describe("a piece of an image's bytes", () => {
  const sessionID = "ses_picture";
  const piece = (image: unknown, extra: Record<string, unknown> = {}) => ({
    frames: [],
    image,
    kind: "history",
    session_id: sessionID,
    v: 1,
    ...extra,
  });

  test("reads a piece and the cursor of the next one", () => {
    const whole: unknown = piece({ data: "QUJD", next: "~4:pic.sig" });
    const read: unknown = readAgentStreamImagePiece(whole, sessionID);
    expect(read).toEqual(whole);
    expect(readAgentStreamImagePiece(piece({ data: "QUI=" }), sessionID)?.image).toEqual({
      data: "QUI=",
    });
  });

  test("refuses a page that is not one piece of this session's image", () => {
    for (const value of [
      piece({ data: "QUJD" }, { session_id: "ses_other" }),
      piece({ data: "QUJD" }, { frames: [{ kind: "message" }] }),
      piece({ data: "QUJD" }, { kind: "replay" }),
      piece({ data: "QUJD" }, { v: 2 }),
      piece(undefined),
      piece({ data: "QUJ" }),
      piece({ data: "QU!D" }),
      piece({ data: "QUJD", next: "" }),
      piece({ data: "QUJD", next: "c".repeat(AGENT_STREAM_HISTORY_CURSOR_BYTES + 1) }),
      null,
    ]) {
      expect(readAgentStreamImagePiece(value, sessionID)).toBeUndefined();
    }
  });

  test("takes as a piece's data only padded base64 with no other character", () => {
    for (const data of ["QUJD", "QUI=", "QQ==", "QUJDQUI="]) {
      expect(readAgentStreamImagePiece(piece({ data }), sessionID)?.image).toEqual({ data });
    }
    for (const data of ["QUI", "Q===", "QQ=A", "QUJD\n", "QU JD", "QUJD===="]) {
      expect(readAgentStreamImagePiece(piece({ data }), sessionID)).toBeUndefined();
    }
  });
});
