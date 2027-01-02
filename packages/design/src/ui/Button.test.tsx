import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { Button, type ButtonProps } from "./Button";
import { Collapsible } from "./Collapsible";
import { CONTROL_TARGET } from "./control-size";
import { Menu, MenuTrigger } from "./Menu";
import { TooltipsOff } from "./TooltipsOff";

test("a button is a native button of type button that runs its press", () => {
  const press = mock(() => {});
  render(<Button onClick={press}>Accept</Button>);
  const button = screen.getByRole("button", { name: "Accept" });
  expect(button.getAttribute("type")).toBe("button");
  fireEvent.click(button);
  expect(press).toHaveBeenCalledTimes(1);
});

// If this test fails because it is brittle, delete it.
test("a compact secondary button keeps the narrow-screen target and the shared focus ring", () => {
  render(<Button variant="secondary-compact">Stop</Button>);
  const button = screen.getByRole("button", { name: "Stop" });
  expect(button.className).toBe(
    `${CONTROL_TARGET} inline-flex min-h-11 shrink-0 items-center justify-center rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2 border-border-strong text-text-muted not-aria-disabled:hover:border-accent aria-disabled:not-data-palette:opacity-60 aria-disabled:data-palette:text-text-disabled`
  );
  expect(button.hasAttribute("data-design-focus")).toBe(true);
});

test("a compact button has smaller words and sides, and the height and press area of every button", () => {
  const { rerender } = render(<Button variant="primary">Approve</Button>);
  const button = screen.getByRole("button", { name: "Approve" });
  const words = () => new Set(button.classList);
  const usual = words();
  rerender(
    <Button size="compact" variant="primary">
      Approve
    </Button>
  );
  const compact = words();
  expect([...usual].filter((word) => !compact.has(word)).sort()).toEqual(["px-3", "text-sm"]);
  expect([...compact].filter((word) => !usual.has(word)).sort()).toEqual(["px-2", "text-xs"]);
  expect(button.hasAttribute("data-design-focus")).toBe(true);
});

test("a small secondary button takes the shared target and focus ring, and keeps its label on one line", () => {
  render(<Button variant="secondary-small">Details</Button>);
  const button = screen.getByRole("button", { name: "Details" });
  expect(button.hasAttribute("data-design-focus")).toBe(true);
  expect(button.className).toContain(CONTROL_TARGET);
  expect(button.className).toContain("whitespace-nowrap");
});

test("the compact and the small look fade alike while held, and take the held colour of a named palette in place of the fade", () => {
  render(
    <>
      <Button variant="secondary-compact">Stop</Button>
      <Button variant="secondary-small">Details</Button>
    </>
  );
  const held = screen
    .getAllByRole("button")
    .map((button) => [...button.classList].filter((word) => word.startsWith("aria-disabled:")));
  expect(held).toEqual([
    ["aria-disabled:not-data-palette:opacity-60", "aria-disabled:data-palette:text-text-disabled"],
    ["aria-disabled:not-data-palette:opacity-60", "aria-disabled:data-palette:text-text-disabled"],
  ]);
});

test("a button that draws less on a phone keeps its whole name at every width", () => {
  render(
    <>
      <Button phone={{ icon: "reply" }}>Reply</Button>
      <Button phone={{ hides: " request for changes" }}>Send</Button>
    </>
  );
  const reply = screen.getByRole("button", { name: "Reply" });
  expect(reply.querySelector("svg")?.parentElement?.className).toBe("md:hidden");
  expect(screen.getByText("Reply").className).toBe("max-md:sr-only");
  const send = screen.getByRole("button", { name: "Send request for changes" });
  expect(send.querySelector("span > span")?.className).toBe("max-md:sr-only");
  expect(send.textContent).toBe("Send request for changes");
});

test.each([
  ["success", ["not-aria-disabled:hover:text-success-hover"]],
  ["danger", []],
] as const)(
  "a %s-outline button has a line and words in its colour, no fill, and the size of the other buttons",
  (role, underThePointer) => {
    render(
      <>
        <Button variant={`${role}-outline`}>Decide</Button>
        <Button variant="ghost">Later</Button>
      </>
    );
    const words = [...screen.getByRole("button", { name: "Decide" }).classList];
    const other = [...screen.getByRole("button", { name: "Later" }).classList];
    expect(words.filter((word) => !other.includes(word))).toEqual([
      `border-callout-${role}-line`,
      `text-${role}`,
      ...underThePointer,
    ]);
    expect(other.filter((word) => !words.includes(word))).toEqual([
      "border-transparent",
      "text-text",
      "aria-expanded:bg-surface-hover",
    ]);
  }
);

test("a refused button keeps its label and Tab stop, says why, and a press does nothing", () => {
  const press = mock(() => {});
  render(
    <form onSubmit={press}>
      <Button
        aria-describedby="hint"
        onClick={press}
        refused="Checks have not passed"
        type="submit"
      >
        Merge
      </Button>
      <p id="hint">Merges into main</p>
    </form>
  );
  const button = screen.getByRole("button", { name: "Merge" });
  expect(button.getAttribute("aria-disabled")).toBe("true");
  expect(button.hasAttribute("disabled")).toBe(false);
  expect(button.tabIndex).toBe(0);
  const [hint, reason] = (button.getAttribute("aria-describedby") ?? "").split(" ");
  expect(hint).toBe("hint");
  expect(document.getElementById(reason ?? "")?.textContent).toBe("Checks have not passed");
  fireEvent.click(button);
  expect(press).not.toHaveBeenCalled();
});

test("a press of a refused button tells its owner, and a press of a pending or an open one does not", () => {
  const press = mock(() => {});
  const refusedPress = mock(() => {});
  const button = (held: Pick<ButtonProps, "pending" | "refused">) => (
    <Button {...held} onClick={press} onRefusedPress={refusedPress}>
      Merge
    </Button>
  );
  const view = render(button({ refused: "Checks have not passed" }));
  fireEvent.click(screen.getByRole("button", { name: "Merge" }));
  expect(refusedPress).toHaveBeenCalledTimes(1);
  expect(press).not.toHaveBeenCalled();
  view.rerender(button({ pending: true, refused: "Checks have not passed" }));
  fireEvent.click(screen.getByRole("button", { name: "Merge" }));
  view.rerender(button({}));
  fireEvent.click(screen.getByRole("button", { name: "Merge" }));
  expect(refusedPress).toHaveBeenCalledTimes(1);
  expect(press).toHaveBeenCalledTimes(1);
});

for (const [state, held] of [
  ["busy", { pending: true }],
  ["refused", { refused: "Another change is being saved" }],
] as const) {
  test(`a press on a ${state} submit button asks for a missing value, and sends nothing`, () => {
    const sent = mock(() => {});
    const asked = mock(() => {});
    render(
      <form onSubmit={sent}>
        <input aria-label="Repository" onInvalid={asked} required />
        <Button {...held} type="submit">
          Add source
        </Button>
        <Button {...held}>Cancel</Button>
      </form>
    );
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(asked).not.toHaveBeenCalled();
    const submit = screen.getByRole("button", { name: /^Add source/ });
    fireEvent.click(submit);
    expect(asked).toHaveBeenCalledTimes(1);
    fireEvent.change(screen.getByRole("textbox"), { target: { value: "acme/infra" } });
    fireEvent.click(submit);
    expect(asked).toHaveBeenCalledTimes(1);
    expect(sent).not.toHaveBeenCalled();
  });
}

test("a press on a held submit button asks for nothing in a form that validates its own values", () => {
  const sent = mock(() => {});
  const asked = mock(() => {});
  render(
    <form noValidate onSubmit={sent}>
      <input aria-label="Repository" onInvalid={asked} required />
      <Button pending type="submit">
        Add source
      </Button>
    </form>
  );
  fireEvent.click(screen.getByRole("button", { name: /^Add source/ }));
  expect(asked).not.toHaveBeenCalled();
  expect(sent).not.toHaveBeenCalled();
});

test("a press on a held submit button that asks for no check of its form asks for nothing", () => {
  const asked = mock(() => {});
  render(
    <form>
      <input aria-label="Repository" onInvalid={asked} required />
      <Button formNoValidate pending type="submit">
        Save as draft
      </Button>
    </form>
  );
  fireEvent.click(screen.getByRole("button", { name: /^Save as draft/ }));
  expect(asked).not.toHaveBeenCalled();
});

test.each(["noValidate", "hasAttribute", "reportValidity"])(
  "a press on a held submit button asks for a missing value in a form with a field named %s",
  (name) => {
    const asked = mock(() => {});
    render(
      <form>
        <input aria-label="Repository" name={name} onInvalid={asked} required />
        <Button pending type="submit">
          Add source
        </Button>
      </form>
    );
    const field = screen.getByRole<HTMLInputElement>("textbox", { name: "Repository" });
    Object.defineProperty(field.form, name, { value: field });
    fireEvent.click(screen.getByRole("button", { name: /^Add source/ }));
    expect(asked).toHaveBeenCalledTimes(1);
  }
);

test("a refused button shows its reason on hover in place of its own title, and is described by it once", () => {
  render(
    <Button refused="Checks have not passed" title="Merge into main">
      Merge
    </Button>
  );
  const button = screen.getByRole("button", { name: "Merge" });
  expect(button.title).toBe("Checks have not passed");
  const described = (button.getAttribute("aria-describedby") ?? "").split(" ");
  expect(described.map((id) => document.getElementById(id)?.textContent)).toEqual([
    "Checks have not passed",
  ]);
});

test("inside TooltipsOff a refused button shows no reason on hover and still says why", () => {
  render(
    <TooltipsOff>
      <Button refused="Checks have not passed">Merge</Button>
      <p id="closed">This change is closed</p>
      <Button refused={{ id: "closed", words: "This change is closed" }}>Rebase</Button>
    </TooltipsOff>
  );
  const button = screen.getByRole("button", { name: "Merge" });
  expect(button.hasAttribute("title")).toBe(false);
  expect(screen.getByRole("button", { name: "Rebase" }).hasAttribute("title")).toBe(false);
  const reason = document.getElementById(button.getAttribute("aria-describedby") ?? "");
  expect(reason?.textContent).toBe("Checks have not passed");
});

test.each([
  ["that nothing refuses", {}],
  ["that is pending", { pending: true }],
  ["that is refused", { refused: "Checks have not passed" }],
] as const)("inside TooltipsOff a button %s shows no title of its own", (_, props) => {
  const drawn = (
    <Button title="Merge into main" {...props}>
      Merge
    </Button>
  );
  const { rerender } = render(drawn);
  expect(screen.getByRole("button", { name: "Merge" }).hasAttribute("title")).toBe(true);
  rerender(<TooltipsOff>{drawn}</TooltipsOff>);
  expect(screen.getByRole("button", { name: "Merge" }).hasAttribute("title")).toBe(false);
});

test("a refused button whose reason is on the page is described by that text and does not repeat it", () => {
  const press = mock(() => {});
  const drawn = (refused: ButtonProps["refused"]) => (
    <>
      <p id="reason">Checks have not passed</p>
      <Button
        aria-describedby="hint"
        onClick={press}
        {...(refused === undefined ? {} : { refused })}
      >
        Merge
      </Button>
      <p id="hint">Merges into main</p>
    </>
  );
  const { rerender } = render(drawn({ id: "reason", words: "Checks have not passed" }));
  const button = screen.getByRole("button", { name: "Merge" });
  expect(screen.getAllByText("Checks have not passed")).toHaveLength(1);
  expect(button.getAttribute("aria-describedby")).toBe("hint reason");
  expect(button.title).toBe("Checks have not passed");
  expect(button.getAttribute("aria-disabled")).toBe("true");
  fireEvent.click(button);
  expect(press).not.toHaveBeenCalled();
  rerender(drawn(undefined));
  expect(button.getAttribute("aria-describedby")).toBe("hint");
  expect(button.hasAttribute("title")).toBe(false);
  fireEvent.click(button);
  expect(press).toHaveBeenCalledTimes(1);
});

test("a button that nothing refuses keeps its own title, pending or not", () => {
  const drawn = (pending: boolean) => (
    <Button pending={pending} title="Merge into main">
      Merge
    </Button>
  );
  const { rerender } = render(drawn(false));
  expect(screen.getByRole("button", { name: "Merge" }).title).toBe("Merge into main");
  rerender(drawn(true));
  expect(screen.getByRole("button", { name: "Merge" }).title).toBe("Merge into main");
});

test("a pending button keeps its label, is busy, and a press does nothing", () => {
  const press = mock(() => {});
  render(
    <Button onClick={press} pending>
      Save
    </Button>
  );
  const button = screen.getByRole("button", { name: "Save" });
  expect(button.getAttribute("aria-busy")).toBe("true");
  expect(button.getAttribute("aria-disabled")).toBe("true");
  fireEvent.click(button);
  expect(press).not.toHaveBeenCalled();
});

test("a button draws its icon before its label, hidden from assistive technology", () => {
  render(<Button icon="order">Order</Button>);
  const button = screen.getByRole("button", { name: "Order" });
  const icon = button.firstElementChild;
  expect(icon?.getAttribute("data-icon")).toBe("order");
  expect(icon?.getAttribute("aria-hidden")).toBe("true");
});

test("a plain button, a plain menu trigger and a navigation heading have one look: no border, and 8 px at their sides", () => {
  render(
    <>
      <Button variant="plain">Peek</Button>
      <Menu>
        <MenuTrigger variant="plain">Account</MenuTrigger>
      </Menu>
      <Collapsible label="Projects" variant="navigation">
        <p>The list</p>
      </Collapsible>
    </>
  );
  for (const name of ["Peek", "Account", "Projects"]) {
    const words = [...screen.getByRole("button", { name }).classList];
    expect(
      words.filter((word) => /^(?:border|p[xy]?-)/.test(word)),
      name
    ).toEqual(["px-2"]);
    expect(
      words.filter((word) => word.endsWith("!")),
      name
    ).toEqual([]);
  }
});

test("a button draws a count after its label, with the number's text, the unit and the marks it is given, and its label as a text of its own", () => {
  render(
    <Button count={{ marks: { "data-rows-left": "" }, unit: "left", value: "1234" }}>
      Show the next five
    </Button>
  );
  const button = screen.getByRole("button", { name: "Show the next five · 1234 left" });
  expect(button.querySelector("[data-rows-left]")?.textContent).toBe("1234");
  expect([...(button.firstElementChild?.childNodes ?? [])].map((one) => one.textContent)).toEqual([
    "Show the next five",
    " · ",
    "1234",
    " left",
  ]);
});

test("a link button takes a second line in a narrow place only where it is told to wrap", () => {
  const { rerender } = render(<Button variant="link">Show more</Button>);
  const words = () => [...screen.getByRole("button", { name: "Show more" }).classList];
  expect(words()).toEqual(expect.arrayContaining(["shrink-0", "whitespace-nowrap"]));
  rerender(
    <Button variant="link" wrap>
      Show more
    </Button>
  );
  expect(words()).toEqual(
    expect.arrayContaining([
      "min-w-min",
      "text-left",
      "any-pointer-coarse:before:min-h-[min(44px,2.75rem)]",
    ])
  );
  expect(words()).not.toContain("shrink-0");
  expect(words()).not.toContain("whitespace-nowrap");
});

test("a small button breaks its words in a narrow place only where it is told to wrap", () => {
  const { rerender } = render(<Button variant="secondary-small">Show the next 20</Button>);
  const words = () => [...screen.getByRole("button", { name: "Show the next 20" }).classList];
  const fits = ["min-w-6", "shrink-0", "whitespace-nowrap"];
  expect(words()).toEqual(expect.arrayContaining(fits));
  rerender(
    <Button variant="secondary-small" wrap>
      Show the next 20
    </Button>
  );
  expect(words()).toEqual(expect.arrayContaining(["min-w-0", "max-w-full", "wrap-anywhere"]));
  expect(words().filter((word) => fits.includes(word))).toEqual([]);
  expect(words()).toContain("any-pointer-coarse:before:min-h-[min(44px,2.75rem)]");
});

test("a button draws a count before its label where the words start with it", () => {
  render(
    <Button count={{ place: "before", value: "1,234" }} variant="link">
      more rows below
    </Button>
  );
  expect(screen.getByRole("button", { name: "1,234 more rows below" })).toBeTruthy();
});

test("a compact secondary button with a name draws its icon alone, in its own look", () => {
  render(<Button aria-label="Open beside" icon="square-plus" variant="secondary-compact" />);
  const button = screen.getByRole("button", { name: "Open beside" });
  expect(button.textContent).toBe("");
  expect(button.firstElementChild?.getAttribute("data-icon")).toBe("square-plus");
  expect(button.className).toContain("sm:min-h-7");
});
