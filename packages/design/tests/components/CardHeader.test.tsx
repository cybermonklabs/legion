import { expect, mock, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import {
  ruleDeclarations,
  topLevelBlocks,
  withoutComments,
} from "@legion/design/checks/css-source";
import {
  CARD_HEADER_PLACES,
  CardHeader,
  type CardHeaderAction,
  type CardHeaderIssue,
  type CardHeaderPlace,
  type CardHeaderProps,
  type CardHeaderStatus,
  type CardHeaderWho,
} from "@legion/design/components/CardHeader";
import type { KindValue, PriorityValue, TimeValue } from "@legion/design/components/forms/types";
import { buttonClassName } from "@legion/design/components/recipes";
import { onFakeClock, tick } from "@legion/design/testing/fake-clock";
import { userOnFakeClock } from "@legion/design/testing/user";
import { SIZES } from "@legion/design/theme/tokens";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

const css = readFileSync(new URL("../../css/compositions.css", import.meta.url), "utf8");
const blocks = topLevelBlocks(withoutComments(css));
const tokensCss = readFileSync(new URL("../../css/tokens.css", import.meta.url), "utf8");

/** The declarations of the one rule whose prelude is `prelude`, among `scope`'s blocks. */
function rule(prelude: string, scope = blocks): Record<string, string> {
  const found = scope.filter((block) => block.prelude === prelude);
  expect(found).toHaveLength(1);
  return Object.fromEntries(
    ruleDeclarations(found[0]?.body ?? "").map(({ property, value }) => [property, value])
  );
}

/** The lines of a `grid-template-areas` value, each with its cells single-spaced. */
function areaLines(value: string | undefined): string[] {
  return [...(value ?? "").matchAll(/"([^"]*)"/g)].map(([, line]) =>
    (line ?? "").trim().replace(/\s+/g, " ")
  );
}

function sizeToken(name: string): string | undefined {
  const theme = topLevelBlocks(withoutComments(tokensCss)).find(
    ({ prelude }) => prelude === "@theme static"
  );
  return ruleDeclarations(theme?.body ?? "").find(({ property }) => property === name)?.value;
}

function placeOf(container: HTMLElement, place: CardHeaderPlace): HTMLElement {
  const element = container.querySelector<HTMLElement>(`[data-place="${place}"]`);
  if (element === null) throw new Error(`no ${place} place`);
  return element;
}

function placesOf(container: HTMLElement): HTMLElement[] {
  return [...container.querySelectorAll<HTMLElement>("[data-place]")];
}

function subplacesOf(container: HTMLElement): HTMLElement[] {
  return [...placeOf(container, "status").querySelectorAll<HTMLElement>("[data-status-subplace]")];
}

const issue: CardHeaderIssue = {
  kind: "issue",
  status: { domain: "issue", state: "in_progress" },
  issueKey: "INFRA-1196",
  title: "Dispatch's issue page is redesigned",
  href: "/issues/INFRA-1196",
};
const urgency: PriorityValue = { level: 0, urgency: "blocking" };
const kind: KindValue = { kind: "question", word: "Question" };
const who: CardHeaderWho = {
  author: { kind: "agent", name: "Legion architect" },
  to: [{ kind: "person", name: "Example person" }],
};
const time: TimeValue = {
  relative: "42 min ago",
  full: "11 December 2026, 09:30 UTC",
  dateTime: "2026-12-11T09:30:00Z",
};

function filled(actions: readonly CardHeaderAction[] = []): CardHeaderProps {
  return {
    issue,
    urgency,
    kind,
    who,
    time,
    status: { record: { domain: "ask", state: "open" } },
    actions,
  };
}

test("each place draws its typed value, in the sheet's order", () => {
  expect([...CARD_HEADER_PLACES]).toEqual([
    "issue",
    "urgency",
    "kind",
    "who",
    "time",
    "status",
    "actions",
  ]);
  const onPress = mock();
  const view = render(
    <CardHeader
      {...filled([
        { kind: "button", id: "assign", label: "Assign to me", onPress },
        { kind: "menu", id: "more", label: "More actions", items: [] },
      ])}
    />
  );
  try {
    const { container } = view;
    expect(placesOf(container).map((place) => place.dataset.place)).toEqual([
      ...CARD_HEADER_PLACES,
    ]);
    for (const place of CARD_HEADER_PLACES)
      expect(placeOf(container, place)).toHaveClass(`design-card-header-${place}`);

    const link = within(placeOf(container, "issue")).getByRole("link");
    expect(link).toHaveAttribute("href", "/issues/INFRA-1196");
    expect(link).toHaveTextContent("INFRA-1196");
    expect(link).toHaveTextContent("Dispatch's issue page is redesigned");
    expect(within(link).getByRole("img", { name: "In progress" })).toBeInTheDocument();

    const urgencyPlace = placeOf(container, "urgency");
    const level = within(urgencyPlace).getByText("P0");
    const urgent = within(urgencyPlace).getByText("Blocking");
    expect(level.compareDocumentPosition(urgent) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(urgent).toHaveClass("text-danger");

    const kindPlace = placeOf(container, "kind");
    expect(within(kindPlace).getByText("Question")).toBeInTheDocument();
    expect(kindPlace.querySelector('[data-kind-mark="question"]')).not.toBeNull();

    const whoPlace = placeOf(container, "who");
    const author = within(whoPlace).getByText("Legion architect");
    const to = within(whoPlace).getByText("to");
    const recipient = within(whoPlace).getByText("Example person");
    expect(author.compareDocumentPosition(to) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(to.compareDocumentPosition(recipient) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    const moment = within(placeOf(container, "time")).getByText("42 min ago");
    expect(moment.tagName).toBe("TIME");
    expect(moment).toHaveAttribute("datetime", time.dateTime);

    const record = placeOf(container, "status").querySelector('[data-status-subplace="record"]');
    expect(record).toHaveTextContent("Open");

    const actionsPlace = placeOf(container, "actions");
    expect(within(actionsPlace).getByRole("button", { name: "Assign to me" })).toBeVisible();
    expect(within(actionsPlace).getByRole("button", { name: "More actions" })).toBeVisible();
  } finally {
    view.unmount();
  }
});

test("with no author the who place says its provenance words, and words before an author lead it", () => {
  const words = render(
    <CardHeader who={{ words: "asked", dataAttributes: { "data-provenance": "" } }} time={time} />
  );
  try {
    const place = placeOf(words.container, "who");
    expect(place.textContent).toBe("asked");
    expect(place.querySelector("[data-provenance]")).toHaveTextContent("asked");
    expect(within(place).queryByText("Author unknown")).not.toBeInTheDocument();
    expect(within(place).queryByText("?")).not.toBeInTheDocument();
    expect(within(placeOf(words.container, "time")).getByText("42 min ago")).toBeVisible();
  } finally {
    words.unmount();
  }
  const led = render(
    <CardHeader
      who={{
        author: { kind: "agent", name: "Planner", href: "#planner" },
        beforeAuthor: "Asked by ",
        avatar: false,
      }}
    />
  );
  try {
    const place = placeOf(led.container, "who");
    expect(place.textContent).toBe("Asked by Planner");
    expect(within(place).getByRole("link", { name: "Planner" })).toHaveAttribute(
      "href",
      "#planner"
    );
  } finally {
    led.unmount();
  }
});

test("an empty status place keeps 40 px and 180 px", () => {
  expect([SIZES.statusPlaceHeight, SIZES.statusPlaceMinWidth]).toEqual([40, 180]);
  expect(sizeToken("--size-status-place-height")).toBe("40px");
  expect(sizeToken("--size-status-place-min-width")).toBe("180px");
  const status = rule(".design-card-header-status");
  expect(status["grid-area"]).toBe("status");
  expect(status["min-height"]).toBe("var(--size-status-place-height)");
  expect(status["min-width"]).toBe("var(--size-status-place-min-width)");
  // The status column itself never shrinks below the place's width.
  expect(rule(".design-card-header")["grid-template-columns"]).toBe(
    "auto auto minmax(var(--size-status-place-min-width), 1fr) auto"
  );

  const view = render(<CardHeader />);
  try {
    const { container } = view;
    expect(placesOf(container).map((place) => place.dataset.place)).toEqual([
      ...CARD_HEADER_PLACES,
    ]);
    const place = placeOf(container, "status");
    expect(place).toHaveClass(
      "design-card-header-status",
      "min-h-[var(--size-status-place-height)]",
      "min-w-[var(--size-status-place-min-width)]"
    );
    expect(subplacesOf(container).map((subplace) => subplace.dataset.statusSubplace)).toEqual([
      "record",
      "wording",
      "write",
    ]);
    for (const subplace of subplacesOf(container)) expect(subplace).toBeEmptyDOMElement();
    for (const other of CARD_HEADER_PLACES.filter((name) => name !== "status"))
      expect(placeOf(container, other)).toBeEmptyDOMElement();
  } finally {
    view.unmount();
  }
});

test("below 32 rem the groups take four lines, in order", () => {
  expect(rule(".design-card-header-frame")).toEqual({
    "container-type": "inline-size",
    "container-name": "card-header",
  });
  const wide = rule(".design-card-header");
  expect(areaLines(wide["grid-template-areas"])).toEqual([
    "issue urgency urgency kind",
    "who time status actions",
  ]);
  expect(wide["padding-block"]).toBe("var(--space-3)");
  expect(wide["padding-inline"]).toBe("var(--size-content-edge)");
  expect(wide["row-gap"]).toBe("var(--space-2)");
  expect(wide["column-gap"]).toBe("var(--space-2)");

  const narrowBlocks = blocks.filter(
    ({ prelude }) => prelude === "@container card-header (width < 32rem)"
  );
  expect(narrowBlocks).toHaveLength(1);
  const narrow = rule(".design-card-header", topLevelBlocks(narrowBlocks[0]?.body ?? ""));
  expect(areaLines(narrow["grid-template-areas"])).toEqual([
    "issue kind",
    "urgency urgency",
    "who time",
    "status actions",
  ]);
  expect(narrow["padding-inline"]).toBe("var(--size-content-edge-narrow)");
  // The layout reads the frame it is given, never the window.
  expect(blocks.filter(({ prelude }) => prelude.startsWith("@media"))).toEqual([]);
  for (const place of CARD_HEADER_PLACES)
    expect(rule(`.design-card-header-${place}`)["grid-area"]).toBe(place);

  const view = render(<CardHeader {...filled()} />);
  try {
    const frame = view.container.firstElementChild;
    expect(frame?.tagName).toBe("HEADER");
    expect(frame).toHaveClass("design-card-header-frame");
    const grid = frame?.firstElementChild;
    expect(grid).toHaveClass("design-card-header");
    expect([...(grid?.children ?? [])].map((child) => child.getAttribute("data-place"))).toEqual([
      ...CARD_HEADER_PLACES,
    ]);
    const narrowOrder = areaLines(narrow["grid-template-areas"]).flatMap((line) => [
      ...new Set(line.split(" ")),
    ]);
    expect(narrowOrder).toEqual(["issue", "kind", "urgency", "who", "time", "status", "actions"]);
  } finally {
    view.unmount();
  }
});

const retry = mock();
type Subplace = keyof CardHeaderStatus;
type StateRow = readonly [Subplace, string, CardHeaderStatus[Subplace], string?];
const STATE_TABLE: readonly StateRow[] = [
  ["record", "empty", undefined],
  ["record", "pending", { domain: "approval", state: "pending" }, "Pending"],
  ["record", "done", { domain: "ask", state: "answered" }, "Answered"],
  ["record", "failed", { word: "Could not load.", tone: "danger" }, "Could not load."],
  ["wording", "empty", undefined],
  ["wording", "rewriting", { word: "Rewriting…" }, "Rewriting…"],
  ["wording", "rewritten", { word: "Rewritten" }, "Rewritten"],
  ["wording", "rewrite-failed", { word: "Rewrite failed.", tone: "danger" }, "Rewrite failed."],
  ["write", "empty", undefined],
  ["write", "pending", { word: "Sending…" }, "Sending…"],
  ["write", "done", { word: "Sent", tone: "success" }, "Sent"],
  [
    "write",
    "failed",
    {
      word: "Could not send.",
      tone: "danger",
      action: { kind: "button", id: "retry", label: "Retry", onPress: retry },
    },
    "Could not send.",
  ],
];

test("a status change replaces the words in its subplace and moves no other place", () => {
  const base: CardHeaderStatus = {
    record: { domain: "ask", state: "answered" },
    wording: { word: "Rewritten" },
    write: { word: "Sent", tone: "success" },
  };
  const view = render(<CardHeader {...filled()} status={base} />);
  try {
    const { container } = view;
    const places = placesOf(container);
    const subplaces = subplacesOf(container);
    const baseWords = subplaces.map((subplace) => subplace.innerHTML);
    const order = ["record", "wording", "write"] as const;
    for (const [subplace, _state, value, word] of STATE_TABLE) {
      view.rerender(<CardHeader {...filled()} status={{ ...base, [subplace]: value }} />);
      const now = placesOf(container);
      expect(now.map((place) => place.dataset.place)).toEqual([...CARD_HEADER_PLACES]);
      now.forEach((place, index) => {
        expect(place).toBe(places[index] as HTMLElement);
      });
      const current = subplacesOf(container);
      current.forEach((element, index) => {
        expect(element).toBe(subplaces[index] as HTMLElement);
        expect(element.dataset.statusSubplace).toBe(order[index]);
        if (order[index] !== subplace) expect(element.innerHTML).toBe(baseWords[index] as string);
      });
      const changed = current[order.indexOf(subplace)] as HTMLElement;
      if (word === undefined) expect(changed).toBeEmptyDOMElement();
      else expect(within(changed).getByText(word)).toBeVisible();
    }
    const failed = subplacesOf(container)[2] as HTMLElement;
    expect(within(failed).getByRole("button", { name: "Retry" })).toBeVisible();
    view.rerender(<CardHeader {...filled()} status={base} />);
    expect(subplacesOf(container).map((subplace) => subplace.innerHTML)).toEqual(baseWords);
  } finally {
    view.unmount();
  }
});

test("a long failure stays readable through its own disclosure and moves no place", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const detail = "The server refused the write: the ask was answered in another tab.";
    const view = render(
      <CardHeader
        {...filled()}
        status={{ write: { word: "Could not send.", tone: "danger", detail } }}
      />
    );
    try {
      const places = placesOf(view.container);
      const write = subplacesOf(view.container)[2] as HTMLElement;
      expect(within(write).getByText("Could not send.")).toHaveClass("text-danger");
      expect(screen.queryByText(detail)).not.toBeInTheDocument();
      await user.click(within(write).getByRole("button", { name: "Details: Could not send." }));
      await tick(0);
      expect(screen.getByRole("dialog", { name: "Could not send." })).toHaveTextContent(detail);
      placesOf(view.container).forEach((place, index) => {
        expect(place).toBe(places[index] as HTMLElement);
      });
    } finally {
      view.unmount();
    }
  }));

test("a typed toggle keeps its pressed state, data attributes and tooltip", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const onPress = mock();
    const view = render(
      <CardHeader
        status={{
          record: {
            word: "Open",
            testId: "record-state",
            dataAttributes: { "data-record-state": "open" },
          },
          wording: {
            word: "",
            action: {
              kind: "button",
              id: "wording",
              label: "Original",
              pressed: true,
              tooltip: "Show the rewrite",
              dataAttributes: { "data-wording": "original" },
              onPress,
            },
          },
        }}
      />
    );
    try {
      expect(screen.getByTestId("record-state")).toHaveTextContent("Open");
      expect(screen.getByTestId("record-state")).toHaveAttribute("data-record-state", "open");
      const button = screen.getByRole("button", { name: "Original" });
      expect(button).toHaveAttribute("aria-pressed", "true");
      expect(button).toHaveAttribute("data-wording", "original");
      expect(button).not.toHaveAttribute("title");
      await user.hover(button);
      await tick(300);
      expect(screen.getByRole("tooltip")).toHaveTextContent("Show the rewrite");
      await user.click(button);
      expect(onPress).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
    }
  }));

test("actions draw the foundation Button and Menu, keeping pending, refused and held", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const assign = mock();
    const snooze = mock();
    const archive = mock();
    const view = render(
      <CardHeader
        actions={[
          { kind: "button", id: "assign", label: "Assign to me", onPress: assign },
          {
            kind: "button",
            id: "snooze",
            label: "Snooze",
            iconOnly: true,
            glyph: "M8 14a6 6 0 1 0 0-12 6 6 0 0 0 0 12ZM8 5v3l2 2",
            refused: "Only the assignee may snooze",
            onPress: snooze,
          },
          {
            kind: "button",
            id: "send",
            label: "Send",
            variant: "primary",
            pending: true,
            onPress: () => {},
          },
          { kind: "button", id: "move", label: "Move", held: true, onPress: () => {} },
          {
            kind: "menu",
            id: "more",
            label: "More actions",
            items: [
              { id: "archive", label: "Archive", onSelect: archive },
              { id: "copy", label: "Copy link", disabled: true, onSelect: () => {} },
            ],
          },
          { kind: "menu", id: "held", label: "Held actions", held: true, items: [] },
        ]}
      />
    );
    try {
      const actions = placeOf(view.container, "actions");
      const assignButton = within(actions).getByRole("button", { name: "Assign to me" });
      expect(assignButton.className).toBe(buttonClassName({ variant: "ghost" }));
      await user.click(assignButton);
      expect(assign).toHaveBeenCalledTimes(1);

      const snoozeButton = within(actions).getByRole("button", { name: "Snooze" });
      expect(snoozeButton.className).toBe(buttonClassName({ variant: "ghost", iconOnly: true }));
      expect(snoozeButton).toHaveAttribute("aria-disabled", "true");
      expect(snoozeButton).toHaveAccessibleDescription("Only the assignee may snooze");
      expect(snoozeButton.querySelector("svg")).toHaveAttribute("aria-hidden", "true");
      expect(snoozeButton).not.toHaveTextContent("Snooze");
      await user.click(snoozeButton);
      expect(snooze).not.toHaveBeenCalled();

      const send = within(actions).getByRole("button", { name: "Send" });
      expect(send.className).toBe(buttonClassName({ variant: "primary" }));
      expect(send).toHaveAttribute("aria-busy", "true");
      expect(within(actions).getByRole("button", { name: "Move" })).toHaveAttribute(
        "aria-disabled",
        "true"
      );

      expect(within(actions).getByRole("button", { name: "Held actions" })).toHaveAttribute(
        "aria-disabled",
        "true"
      );
      await user.click(within(actions).getByRole("button", { name: "More actions" }));
      await tick(32, 16);
      const menu = screen.getByRole("menu", { name: "More actions" });
      expect(within(menu).getByRole("menuitem", { name: "Copy link" })).toHaveAttribute(
        "data-disabled"
      );
      await user.click(within(menu).getByRole("menuitem", { name: "Archive" }));
      await tick(32, 16);
      expect(archive).toHaveBeenCalledTimes(1);
      expect(screen.queryByRole("menu")).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }));

test("a copy action keeps the header's focus through success, an external failure and retry", async () => {
  const user = userEvent.setup();
  const nativeWrite = navigator.clipboard.writeText.bind(navigator.clipboard);
  let refused = false;
  const clipboard = spyOn(navigator.clipboard, "writeText").mockImplementation((text) =>
    refused ? Promise.reject(new Error("Clipboard refused")) : nativeWrite(text)
  );
  const originalCommand = Object.getOwnPropertyDescriptor(document, "execCommand");
  Object.defineProperty(document, "execCommand", {
    configurable: true,
    value: () => false,
  });
  const failure = document.createElement("div");
  document.body.append(failure);
  const reference = "dispatch://CORE-1/ask/example";
  const view = render(
    <CardHeader
      actions={[
        {
          kind: "copy",
          id: "reference",
          value: reference,
          what: "reference",
          text: "Reference",
          copiedMark: true,
          failureIn: failure,
          dataAttributes: { "data-copy-ref": "" },
        },
      ]}
    />
  );
  try {
    const actions = placeOf(view.container, "actions");
    const button = within(actions).getByRole<HTMLButtonElement>("button", {
      name: `Copy reference ${reference}`,
    });
    expect(button).toHaveTextContent("Reference");
    await user.tab();
    expect(button).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(await navigator.clipboard.readText()).toBe(reference);
    await waitFor(() => expect(button.querySelector("[data-copy-mark]")).toBeInTheDocument());
    expect(button).toHaveFocus();
    refused = true;
    await user.keyboard("{Enter}");
    expect(await within(failure).findByText(reference, { exact: true })).toBeVisible();
    expect(failure).toHaveTextContent("Copy failed");
    expect(actions).not.toHaveTextContent("Copy failed");
    expect(button).toHaveFocus();
    refused = false;
    await user.keyboard("{Enter}");
    await waitFor(() => expect(button.querySelector("[data-copy-mark]")).toBeInTheDocument());
    expect(failure).not.toHaveTextContent("Copy failed");
    expect(button).toHaveFocus();
    view.rerender(
      <CardHeader
        actions={[
          {
            kind: "copy",
            id: "reference",
            value: reference,
            what: "reference",
            copiedMark: true,
            failureIn: failure,
          },
        ]}
      />
    );
    expect(within(actions).getByRole("button", { name: `Copy reference ${reference}` })).toBe(
      button
    );
    expect(button).not.toHaveTextContent("Reference");
  } finally {
    view.unmount();
    failure.remove();
    clipboard.mockRestore();
    if (originalCommand === undefined) Reflect.deleteProperty(document, "execCommand");
    else Object.defineProperty(document, "execCommand", originalCommand);
  }
});
