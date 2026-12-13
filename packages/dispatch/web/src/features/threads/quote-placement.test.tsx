import { expect, test } from "bun:test";
import { act, cleanup, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useRef, useState } from "react";

import { useQuotePlacement, withQuote } from "./quote-reply";

function QuoteBox({ takeFocus }: { takeFocus?: () => boolean }) {
  const [text, setText] = useState("");
  const field = useRef<HTMLTextAreaElement>(null);
  const place = useQuotePlacement(field, text, undefined, takeFocus);
  return (
    <>
      <textarea
        aria-label="Reply"
        onChange={(event) => setText(event.currentTarget.value)}
        ref={field}
        value={text}
      />
      <button
        onClick={() => {
          const quoted = withQuote(text, ["The ledger recovers."]);
          if (quoted === null) throw new Error("the quote is empty");
          place(quoted);
          setText(quoted.text);
        }}
        type="button"
      >
        Quote reply
      </button>
    </>
  );
}

test("default quote placement still focuses the field with the caret after its quote", async () => {
  const user = userEvent.setup();
  const view = render(<QuoteBox />);
  try {
    await user.click(view.getByRole("button", { name: "Quote reply" }));
    const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
    expect(field.value).toBe("> The ledger recovers.\n\n");
    expect(document.activeElement, "default quote placement must keep its focus landing").toBe(
      field
    );
    expect([field.selectionStart, field.selectionEnd]).toEqual([
      field.value.length,
      field.value.length,
    ]);
  } finally {
    act(cleanup);
  }
});

test("a refused quote landing keeps the draft and leaves focus on the pressed control", async () => {
  const user = userEvent.setup();
  const view = render(<QuoteBox takeFocus={() => false} />);
  try {
    const quote = view.getByRole("button", { name: "Quote reply" });
    await user.click(quote);
    const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
    expect(field.value).toBe("> The ledger recovers.\n\n");
    expect(document.activeElement, "refused quote placement must keep the reader's focus").toBe(
      quote
    );
    expect(field.style.height, "refused quote placement must not resize the reader's page").toBe(
      ""
    );
  } finally {
    act(cleanup);
  }
});
