import { expect, test } from "bun:test";

import { type ComparedRead, comparedTexts } from "./artifact-version";
import { ApiError } from "./client";

const pending: ComparedRead = { data: undefined, error: null, isError: false };

const failed: ComparedRead = {
  data: undefined,
  error: new ApiError(503, { error: "busy" }),
  isError: true,
};

function text(markdown: string): ComparedRead {
  return {
    data: {
      authors: [],
      created_at: "2026-09-09T00:00:00Z",
      markdown,
      named: false,
      number: 1,
      summary: null,
    },
    error: null,
    isError: false,
  };
}

const storedFile: ComparedRead = {
  data: {
    blob: new Blob(['{"markdown":"","number":1}'], { type: "application/json" }),
    mime: "application/json",
    version: 1,
  },
  error: null,
  isError: false,
};

test("a side that answered a stored file's bytes fails the compare, on either side", () => {
  expect(comparedTexts(storedFile, text("After\n"))).toBe("failed");
  expect(comparedTexts(text("Before\n"), storedFile)).toBe("failed");
});

test("a side whose read failed fails the compare, on either side", () => {
  expect(comparedTexts(failed, text("After\n"))).toBe("failed");
  expect(comparedTexts(text("Before\n"), failed)).toBe("failed");
});

test("the compare is loading while a read is out and neither side has failed", () => {
  expect(comparedTexts(pending, pending)).toBe("loading");
  expect(comparedTexts(pending, text("After\n"))).toBe("loading");
  expect(comparedTexts(text("Before\n"), pending)).toBe("loading");
});

test("a failed read or a stored file's bytes fails the compare beside a read still out", () => {
  expect(comparedTexts(failed, pending)).toBe("failed");
  expect(comparedTexts(pending, failed)).toBe("failed");
  expect(comparedTexts(storedFile, pending)).toBe("failed");
  expect(comparedTexts(pending, storedFile)).toBe("failed");
});

test("two texts are the compare's, an empty text included", () => {
  expect(comparedTexts(text("Before\n"), text("After\n"))).toEqual({
    after: "After\n",
    before: "Before\n",
  });
  expect(comparedTexts(text(""), text("After\n"))).toEqual({ after: "After\n", before: "" });
  expect(comparedTexts(text("Before\n"), text(""))).toEqual({ after: "", before: "Before\n" });
  expect(comparedTexts(text(""), text(""))).toEqual({ after: "", before: "" });
});

test("a compare that is drawn stays when a later read of a side gets no answer, and goes when Dispatch refuses it", () => {
  const after = text("After\n");
  const later = (status: number): ComparedRead => ({
    ...text("Before\n"),
    error: new ApiError(status, { error: "no" }),
    isError: true,
  });
  expect(comparedTexts(later(503), after)).toEqual({ after: "After\n", before: "Before\n" });
  expect(comparedTexts(after, later(503))).toEqual({ after: "Before\n", before: "After\n" });
  expect(comparedTexts(later(403), after)).toBe("failed");
  expect(comparedTexts(after, later(404))).toBe("failed");
});
