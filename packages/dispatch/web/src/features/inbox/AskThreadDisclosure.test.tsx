import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { linkHoverText, linkText } from "../../theme/shell-classes";
import type { AskThreadQuery } from "./AskThread";
import { AskThreadDisclosure } from "./AskThreadDisclosure";
import { answeredAsk, thread } from "./ask-card-fixture";

/** An answered question with no reply, which takes one: the disclosure draws Write a reply. */
const answered = answeredAsk();

const read = thread(answered);

/** The class `main` gives every link of the disclosure. */
const MAIN_LINK = `mt-3 min-h-11 text-sm font-medium ${linkText} ${linkHoverText}`;

function drawn(query: AskThreadQuery) {
  return render(
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient()}>
        <AskThreadDisclosure ask={answered} order="oldest" thread={query} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

// The thread's two links (`THREAD_TONES`' `link`): with no palette, Write a reply and the retry
// of a read that failed each hold the classes `main`'s lines set.
test("the thread's links drawn with no palette hold the classes main's links hold", () => {
  const settled = drawn({ data: read } as unknown as AskThreadQuery);
  try {
    expect(settled.getByRole("button", { name: "Write a reply" }).className).toBe(MAIN_LINK);
  } finally {
    settled.unmount();
  }
  const failed = drawn({
    error: new Error("down"),
    isError: true,
    refetch: () => undefined,
  } as unknown as AskThreadQuery);
  try {
    expect(failed.getByRole("button", { name: "Replies unavailable — retry" }).className).toBe(
      MAIN_LINK
    );
  } finally {
    failed.unmount();
  }
});
