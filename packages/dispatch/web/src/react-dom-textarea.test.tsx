import { expect, test } from "bun:test";
import { act, cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

/** A controlled textarea as every writing box draws one: the host holds the text, and a button
 *  stands for a write of the host's own, a send that empties the box. */
function Box({ initial }: { initial: string }): ReactNode {
  const [text, setText] = useState(initial);
  return (
    <>
      <textarea aria-label="Words" onChange={(event) => setText(event.target.value)} value={text} />
      <button onClick={() => setText("")} type="button">
        Send
      </button>
    </>
  );
}

// React 19.2.8 writes a controlled textarea's defaultValue on each change, which replaces the
// textarea's text node and ends Chromium's run of typing, so one undo took back one character.
// The root's patches/react-dom@19.2.8.patch stops that write; a bump of react-dom that Bun no
// longer applies the patch to fails here.
test("a controlled textarea keeps the defaultValue it was mounted with as its value changes", async () => {
  try {
    render(<Box initial="Draft" />);
    const box = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Words" });
    expect(box.defaultValue).toBe("Draft");

    await userEvent.type(box, " more");
    expect(box.value).toBe("Draft more");
    expect(box.defaultValue).toBe("Draft");

    await userEvent.click(screen.getByRole("button", { name: "Send" }));
    expect(box.value).toBe("");
    expect(box.defaultValue).toBe("Draft");
  } finally {
    act(() => cleanup());
  }
});
