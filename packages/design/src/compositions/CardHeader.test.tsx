import { expect, test } from "bun:test";
import { fireEvent, render, screen, within } from "@testing-library/react";
import {
  CARD_HEADER_PLACES,
  CardByline,
  type CardBylineProps,
  CardHeader,
  type CardHeaderPlace,
  type CardHeaderProps,
  type CardHeaderSnooze,
} from "./index";

const nothing = () => {};

const list = (name: string, id = name.replaceAll(/\W/gu, "-")) => ({
  button: {
    "aria-expanded": false,
    "aria-haspopup": "listbox",
    "aria-labelledby": `${id}-name ${id}-shown`,
    onClick: nothing,
  } as const,
  name,
  nameId: `${id}-name`,
  shownId: `${id}-shown`,
});

const values = {
  actions: {
    assign: { label: "Assign to me", name: "Assign CORE-1 to me", onPress: nothing },
    dismiss: { label: "Dismiss", name: "Dismiss: Ship it?", onPress: nothing },
    more: { button: { onClick: nothing }, copied: false, name: "More" },
    pin: { label: "Pin", onPress: nothing, pressed: false },
    snooze: { hint: "Snooze Ship it?", list: list("Snooze Ship it?"), until: null, word: "Snooze" },
  },
  issue: { href: "/issues/CORE-1", issueKey: "CORE-1", kind: "issue", title: "Review the plan" },
  kind: { sign: "question", word: "Question" },
  mark: { checked: false, label: "Select Ship it?", onCheckedChange: nothing },
  notes: [
    {
      alert: true,
      discard: { label: "Discard", onPress: nothing },
      id: "snooze",
      kind: "refused",
      retry: { label: "Retry", onPress: nothing },
      words: "Could not snooze Ship it?.",
    },
  ],
  priority: { chevron: true, level: 1, list: list("Priority of CORE-1"), waits: false },
  replied: "Rae",
  status: { issue: { state: "todo", word: "Todo" }, record: "Answered" },
  urgency: "high",
} satisfies CardHeaderProps;

const byline = {
  asked: "asked",
  time: {
    dateTime: "2027-01-02T09:00:00Z",
    short: "2h ago",
    title: "2 January 2027, 09:00",
    words: "2 hours ago",
  },
  who: { avatar: { kind: "person", name: "Alice" }, title: "Alice" },
} satisfies CardBylineProps;

function Card() {
  return (
    <>
      <CardHeader {...values} />
      <CardByline {...byline}>Alice</CardByline>
    </>
  );
}

test("the card's head and its second line draw every value they are given", () => {
  const { container } = render(<Card />);
  const expected = {
    actions: /Assign to me.*Dismiss/,
    assign: /^Assign to me$/,
    dismiss: /^Dismiss$/,
    issue: /CORE-1\s+Review the plan/,
    kind: /^Question$/,
    mark: /^$/,
    more: /^$/,
    note: /Could not snooze Ship it\?\.RetryDiscard/,
    pin: /^$/,
    priority: /P1/,
    replied: /Rae replied/,
    snooze: /Snooze/,
    status: /Answered/,
    time: /^2 hours ago2h ago$/,
    urgency: /^High$/,
    who: /^Alice$/,
  } satisfies Record<CardHeaderPlace, RegExp>;
  for (const [name, text] of Object.entries(expected)) {
    expect(container.querySelector(`[data-place="${name}"]`)?.textContent, name).toMatch(text);
  }
  expect(screen.getByRole("link", { name: "CORE-1 Review the plan" }).getAttribute("href")).toBe(
    "/issues/CORE-1"
  );
  for (const name of [
    "Priority of CORE-1 P1",
    "Assign CORE-1 to me",
    "Snooze Ship it?",
    "Dismiss: Ship it?",
    "Pin",
    "More",
  ]) {
    expect(screen.getByRole("button", { name }), name).toBeDefined();
  }
  expect(screen.getByRole("checkbox", { name: "Select Ship it?" })).toBeDefined();
  expect(screen.getByRole("img", { name: "Urgency: High" })).toBeDefined();
});

test("a head without a value draws no place for it", () => {
  const { container } = render(<CardHeader />);
  const drawn = [...container.querySelectorAll("[data-place]")].map((place) =>
    place.getAttribute("data-place")
  );
  expect(drawn).toEqual(["controls", "note"]);
});

test("the head draws its places in the card's order, and who asked and when after them", () => {
  const { container } = render(<Card />);
  const places: readonly string[] = CARD_HEADER_PLACES;
  const drawn = [...container.querySelectorAll("[data-place]")]
    .map((place) => place.getAttribute("data-place") ?? "")
    .filter((place) => places.includes(place));
  expect(drawn).toEqual([...places]);
});

const at = { dateTime: "2027-01-04T09:00:00Z", words: "in 2 days" };

test("a snoozed head says when its card comes back, and its press brings it back now", () => {
  const pressed: string[] = [];
  const snooze = (until: CardHeaderSnooze["until"]): CardHeaderSnooze => ({
    hint: "Un-snooze Ship it?",
    press: { name: "Un-snooze Ship it?", onPress: () => pressed.push("back") },
    until,
    word: "Un-snooze",
  });
  const view = render(<CardHeader actions={{ snooze: snooze(at) }} />);
  const place = view.container.querySelector<HTMLElement>('[data-place="snooze"]');
  expect(place?.textContent).toContain("Back in 2 days");
  expect(place?.querySelector("time")?.getAttribute("datetime")).toBe(at.dateTime);
  fireEvent.click(screen.getByRole("button", { name: "Un-snooze Ship it?" }));
  expect(pressed).toEqual(["back"]);
  view.rerender(<CardHeader actions={{ snooze: snooze("cleared") }} />);
  expect(place?.textContent).toContain("Snoozed until you clear it");
});

test("an inherited priority links the issue it comes from", () => {
  const followed: string[] = [];
  const { container } = render(
    <CardHeader
      priority={{
        ...values.priority,
        description: { id: "why", words: "from CORE-2" },
        source: {
          href: "/issues/CORE-2",
          issueKey: "CORE-2",
          onFollow: (event) => {
            event.preventDefault();
            followed.push("CORE-2");
          },
          word: "from",
        },
      }}
    />
  );
  const source = screen.getByRole("link", { name: "CORE-2" });
  expect(container.querySelector('[data-place="priority"]')?.textContent).toContain("from CORE-2");
  fireEvent.click(source);
  expect(followed).toEqual(["CORE-2"]);
});

test("a level that nobody set is its bars under their name", () => {
  render(<CardHeader priority={{ ...values.priority, level: null }} />);
  const control = screen.getByRole("button", { name: "Priority of CORE-1 No priority" });
  expect(within(control).getByRole("img", { name: "No priority" })).toBeDefined();
  expect(control.textContent).toBe("");
});

test("a note that is no alert stays silent, and a note without Discard draws none", () => {
  render(<CardHeader notes={[{ alert: false, id: "kept", kind: "refused", words: "Saved?" }]} />);
  expect(screen.queryByRole("alert")).toBeNull();
  expect(screen.queryByRole("button")).toBeNull();
  expect(screen.getByText("Saved?")).toBeDefined();
});

test("a failed copy keeps its words for the reader to take", () => {
  render(<CardHeader notes={[{ id: "copy", kind: "uncopied", text: "dispatch://CORE-1" }]} />);
  expect(screen.getByText("dispatch://CORE-1").tagName).toBe("CODE");
});

const element = <span />;
void ({
  // @ts-expect-error a mark is typed data
  mark: element,
  // @ts-expect-error a priority is typed data
  priority: element,
  // @ts-expect-error urgency is a level
  urgency: element,
  // @ts-expect-error a status is typed data
  status: element,
  // @ts-expect-error a replied chip names its agent in words
  replied: element,
  // @ts-expect-error an issue is typed data
  issue: element,
  // @ts-expect-error actions are typed data
  actions: element,
  // @ts-expect-error a kind is typed data
  kind: element,
  // @ts-expect-error notes are typed data
  notes: [element],
} satisfies CardHeaderProps);

void ({
  hint: "Snooze",
  until: null,
  word: "Snooze",
  // @ts-expect-error a snooze opens its list or brings the card back, one of the two
} satisfies CardHeaderSnooze);
