import { expect, test } from "bun:test";
import { QueryClient, QueryObserver } from "@tanstack/react-query";

import { type ComparedRead, comparedTexts } from "./artifact-version";
import type { ArtifactVersionContent, ArtifactVersionText } from "./types";

/** A read out for the first time, which no fetch has failed. */
const pending: ComparedRead = {
  data: undefined,
  errorUpdateCount: 0,
  isError: false,
  isSuccess: false,
};

/** A read whose one fetch failed, as TanStack holds it once that fetch has ended. */
const failed: ComparedRead = {
  data: undefined,
  errorUpdateCount: 1,
  isError: true,
  isSuccess: false,
};

/** That failed read fetched again: TanStack sets a read that holds no answer back to pending, its
 *  error cleared, as the fetch starts, and keeps the count of its failures. */
const failedReadAgain: ComparedRead = {
  data: undefined,
  errorUpdateCount: 1,
  isError: false,
  isSuccess: false,
};

/** A document version holding `markdown`, as a version read answers it. */
function version(markdown: string): ArtifactVersionText {
  return {
    authors: [],
    created_at: "2026-09-09T00:00:00Z",
    markdown,
    named: false,
    number: 1,
    summary: null,
  };
}

/** A read that answered a document version holding `markdown`, which no fetch has failed. */
function text(markdown: string): ComparedRead {
  return { data: version(markdown), errorUpdateCount: 0, isError: false, isSuccess: true };
}

/** A read that answered a document version holding `markdown` after a fetch of it failed: the
 *  count of its failures stays with the answer. */
function textAfterFailure(markdown: string): ComparedRead {
  return { data: version(markdown), errorUpdateCount: 1, isError: false, isSuccess: true };
}

/** A read that answered a stored file's bytes: a file saved as JSON whose fields spell a document
 *  version holding "", kept as the blob it is. */
const storedFile: ComparedRead = {
  data: {
    blob: new Blob(['{"markdown":"","number":1}'], { type: "application/json" }),
    mime: "application/json",
    version: 1,
  },
  errorUpdateCount: 0,
  isError: false,
  isSuccess: true,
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

test("a side whose failed read is read again still fails the compare, on either side", () => {
  expect(comparedTexts(failedReadAgain, text("After\n"))).toBe("failed");
  expect(comparedTexts(text("Before\n"), failedReadAgain)).toBe("failed");
  expect(comparedTexts(failedReadAgain, pending)).toBe("failed");
  expect(comparedTexts(pending, failedReadAgain)).toBe("failed");
  // The same reads out with no failure counted are loading.
  expect(comparedTexts(pending, text("After\n"))).toBe("loading");
  expect(comparedTexts(text("Before\n"), pending)).toBe("loading");
  expect(comparedTexts(pending, pending)).toBe("loading");
});

test("a side that answered after a failed read gives its text, on either side", () => {
  expect(comparedTexts(textAfterFailure("Before\n"), text("After\n"))).toEqual({
    after: "After\n",
    before: "Before\n",
  });
  expect(comparedTexts(text("Before\n"), textAfterFailure(""))).toEqual({
    after: "",
    before: "Before\n",
  });
});

test("a version query that failed keeps the compare failed while it is read again", async () => {
  const client = new QueryClient();
  const failure = Promise.withResolvers<never>();
  const answer = Promise.withResolvers<ArtifactVersionText>();
  let asked = 0;
  // Each read is started by hand here. A refetch the page starts itself goes through the same
  // fetch, and its wait for the page's read budget is an answer held, as the second read's is here.
  const observer = new QueryObserver<ArtifactVersionContent>(client, {
    enabled: false,
    queryFn: () => {
      asked += 1;
      return asked === 1 ? failure.promise : answer.promise;
    },
    queryKey: ["artifact", "A-1", "version", 1],
    retry: false,
  });
  const stop = observer.subscribe(() => {});
  try {
    const first = observer.refetch();
    expect(comparedTexts(observer.getCurrentResult(), text("After\n"))).toBe("loading");
    failure.reject(new Error("read failed"));
    await first;
    expect(comparedTexts(observer.getCurrentResult(), text("After\n"))).toBe("failed");

    const second = observer.refetch();
    const readAgain = observer.getCurrentResult();
    expect(readAgain).toMatchObject({ errorUpdateCount: 1, isError: false, status: "pending" });
    expect(comparedTexts(readAgain, text("After\n"))).toBe("failed");
    expect(comparedTexts(text("Before\n"), readAgain)).toBe("failed");

    answer.resolve(version("Before\n"));
    await second;
    expect(comparedTexts(observer.getCurrentResult(), text("After\n"))).toEqual({
      after: "After\n",
      before: "Before\n",
    });
  } finally {
    stop();
    client.clear();
  }
});
