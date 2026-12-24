import { expect, test } from "bun:test";
import { render } from "@testing-library/react";

import { pressAsInputMethod } from "../__tests__/input-method-keys";
import { submitOnModifiedEnter } from "./submitOnModifiedEnter";

test("the Ctrl+Enter that confirms an input method's word submits nothing, and a plain Ctrl+Enter submits", () => {
  let submitted = 0;
  const view = render(
    <form
      onSubmit={(event) => {
        event.preventDefault();
        submitted += 1;
      }}
    >
      <textarea aria-label="Words" onKeyDown={(event) => submitOnModifiedEnter(event)} />
    </form>
  );
  try {
    const field = view.getByLabelText("Words");
    expect(
      pressAsInputMethod(field, "Enter", {
        beforePlain: () => expect(submitted).toBe(0),
        held: { ctrlKey: true },
      })
    ).toEqual({ composing: true, plain: false, safari: true });
    expect(submitted).toBe(1);
  } finally {
    view.unmount();
  }
});
