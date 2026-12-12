import { expect, mock, test } from "bun:test";
import { Button, type ButtonProps } from "@legion/design/components/Button";
import { RefusableButton } from "@legion/design/components/RefusableButton";
import { buttonClassName } from "@legion/design/components/recipes";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createRef, useState } from "react";

test.each(["primary", "secondary", "ghost", "danger"] as const)(
  "%s uses the shared recipe",
  (variant) => {
    const view = render(<Button variant={variant}>Save</Button>);
    try {
      expect(screen.getByRole("button", { name: "Save" }).className).toBe(
        buttonClassName({ variant })
      );
    } finally {
      view.unmount();
    }
  }
);

test("the default is a secondary button, and native click, press and ref reach the same element", async () => {
  const user = userEvent.setup();
  const click = mock();
  const press = mock();
  const ref = createRef<HTMLButtonElement>();
  const view = render(
    <Button ref={ref} onClick={click} onPress={press}>
      Save
    </Button>
  );
  try {
    const button = screen.getByRole("button", { name: "Save" });
    expect(button).toHaveAttribute("type", "button");
    expect(button.className).toBe(buttonClassName({ variant: "secondary" }));
    expect<HTMLElement | null>(ref.current).toBe(button);
    await user.click(button);
    expect(click).toHaveBeenCalledTimes(1);
    expect(press).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

test.each(["aria-label", "aria-labelledby"] as const)(
  "an icon-only button has an accessible name through %s",
  (attribute) => {
    const props: ButtonProps =
      attribute === "aria-label"
        ? { iconOnly: true, "aria-label": "Close" }
        : { iconOnly: true, "aria-labelledby": "close-name" };
    const view = render(
      <>
        <span id="close-name">Close</span>
        <Button {...props}>
          <svg aria-hidden="true" />
        </Button>
      </>
    );
    try {
      expect(screen.getByRole("button", { name: "Close" })).toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }
);

test("the icon-only type rejects a missing accessible name", () => {
  // @ts-expect-error Icon-only controls require aria-label or aria-labelledby.
  const unnamed: ButtonProps = { iconOnly: true };
  expect(unnamed.iconOnly).toBe(true);
});

test("pending keeps its label and focus and blocks repeat clicks", async () => {
  const user = userEvent.setup();
  const press = mock();
  function Host() {
    const [pending, setPending] = useState(false);
    return (
      <Button
        pending={pending}
        onPress={() => {
          press();
          setPending(true);
        }}
      >
        Save
      </Button>
    );
  }
  const view = render(<Host />);
  try {
    const button = screen.getByRole("button", { name: "Save" });
    await user.click(button);
    expect(button).toHaveFocus();
    expect(button).toHaveAttribute("aria-busy", "true");
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(button).not.toBeDisabled();
    expect(button).toHaveTextContent("Save");
    await user.click(button);
    await user.keyboard("{Enter} ");
    expect(press).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

test.each([true, "Not permitted"])(
  "refused=%s keeps its label, focus and Tab stop",
  async (refused) => {
    const user = userEvent.setup();
    const press = mock();
    const view = render(<Button onPress={press}>Delete</Button>);
    try {
      await user.tab();
      const button = screen.getByRole("button", { name: "Delete" });
      view.rerender(
        <Button refused={refused} onPress={press}>
          Delete
        </Button>
      );
      expect(button).toHaveFocus();
      expect(button).not.toBeDisabled();
      expect(button.tabIndex).toBe(0);
      expect(button).toHaveAttribute("aria-disabled", "true");
      if (typeof refused === "string") expect(button).toHaveAccessibleDescription(refused);
      await user.click(button);
      expect(press).not.toHaveBeenCalled();
    } finally {
      view.unmount();
    }
  }
);

test("held exposes the reason alongside existing descriptions and keeps focus without allowing a click", async () => {
  const user = userEvent.setup();
  const press = mock();
  const click = mock();
  const view = render(
    <>
      <span id="save-context">Issue title</span>
      <Button
        held="Waiting for the server"
        aria-describedby="save-context"
        onClick={click}
        onPress={press}
      >
        Save
      </Button>
    </>
  );
  try {
    await user.tab();
    const button = screen.getByRole("button", { name: "Save" });
    expect(button).toHaveFocus();
    expect(button.tabIndex).toBe(0);
    expect(button).not.toBeDisabled();
    expect(button).toHaveAccessibleDescription("Issue title Waiting for the server");
    await user.click(button);
    expect(button).toHaveFocus();
    expect(press).not.toHaveBeenCalled();
    expect(click).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test.each([
  ["held", true, null, 0],
  ["refused", false, "Select a sample first.", 3],
  ["held and refused", true, "Select a sample first.", 3],
] as const)(
  "%s submit buttons keep refusal callbacks distinct from actions and resume when released",
  async (_state, held, refusal, refusedPresses) => {
    const user = userEvent.setup();
    const press = mock();
    const refusedPress = mock();
    const submit = mock();
    function Form({ held, refusal }: { held: boolean; refusal: string | null }) {
      return (
        <form
          onSubmit={(event) => {
            event.preventDefault();
            submit();
          }}
        >
          {refusal !== null && <p id="save-refusal">{refusal}</p>}
          <RefusableButton
            held={held}
            onPress={press}
            onRefusedPress={refusedPress}
            refusal={refusal}
            refusalShownBy="save-refusal"
            type="submit"
          >
            Save
          </RefusableButton>
        </form>
      );
    }
    const view = render(<Form held={held} refusal={refusal} />);
    try {
      const button = screen.getByRole("button", { name: "Save" });
      await user.tab();
      expect(button).toHaveFocus();
      expect(button).not.toBeDisabled();
      expect(button).toHaveAttribute("aria-disabled", "true");
      if (refusal !== null) expect(button).toHaveAccessibleDescription(refusal);
      await user.click(button);
      await user.keyboard("{Enter} ");
      expect(button).toHaveFocus();
      expect(press).not.toHaveBeenCalled();
      expect(submit).not.toHaveBeenCalled();
      expect(refusedPress).toHaveBeenCalledTimes(refusedPresses);

      view.rerender(<Form held={false} refusal={null} />);
      expect(screen.getByRole("button", { name: "Save" })).toBe(button);
      expect(button).toHaveFocus();
      expect(button).not.toHaveAttribute("aria-disabled");
      expect(button).not.toHaveAccessibleDescription();
      await user.click(button);
      expect(press).toHaveBeenCalledTimes(1);
      expect(submit).toHaveBeenCalledTimes(1);
      expect(refusedPress).toHaveBeenCalledTimes(refusedPresses);
    } finally {
      view.unmount();
    }
  }
);

test("disabled remains a native opt-out from the Tab order", async () => {
  const user = userEvent.setup();
  const press = mock();
  const view = render(
    <>
      <Button disabled onPress={press}>
        Save
      </Button>
      <button type="button">Next</button>
    </>
  );
  try {
    await user.tab();
    expect(screen.getByRole("button", { name: "Next" })).toHaveFocus();
    const button = screen.getByRole("button", { name: "Save" });
    expect(button).toBeDisabled();
    await user.click(button);
    expect(press).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});
