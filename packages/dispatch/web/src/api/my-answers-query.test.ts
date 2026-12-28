import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { answerEntry, answersPage, replyEntry } from "../features/inbox/done-fixture";
import { api } from "./client";
import { myAnswersQuery } from "./queries";

test("Done advances by the answers and replies returned and stops on an empty page", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const reads = spyOn(api, "listMyAnswers")
    .mockResolvedValueOnce(answersPage([answerEntry(), replyEntry()], 200))
    .mockResolvedValueOnce(answersPage([], 200, 2));
  try {
    const data = await client.fetchInfiniteQuery({ ...myAnswersQuery(), pages: 3 });
    expect(data.pageParams).toEqual([0, 2]);
    expect(reads).toHaveBeenCalledTimes(2);
    expect(reads).toHaveBeenLastCalledWith({ limit: 50, offset: 2 });
  } finally {
    reads.mockRestore();
  }
});
