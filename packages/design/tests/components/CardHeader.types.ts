/**
 * Compile-time rows, read by the design program's typecheck (`bun run typecheck`): every place of
 * the card header and every part of the row takes a typed value, never a free element, and the
 * header's actions are the foundation's Button and Menu only. Each `@ts-expect-error` fails the
 * typecheck if its line ever compiles.
 */
import type { CardHeaderProps, CardHeaderRichTitle } from "@legion/design/components/CardHeader";
import type { RowProps } from "@legion/design/components/Row";
import { createElement, type ReactElement } from "react";

const free: ReactElement = createElement("span", null, "free");

/** A header that uses every place with its typed value compiles. */
export const typedHeader: CardHeaderProps = {
  issue: { kind: "issue", issueKey: "INFRA-1196", title: "Title", href: "/issues/INFRA-1196" },
  urgency: { level: 0, urgency: "blocking" },
  kind: { kind: "question", word: "Question" },
  who: { author: { kind: "person", name: "Ada" }, to: [{ kind: "agent", name: "Legion" }] },
  time: { relative: "2h ago", full: "11 December 2026, 09:30 UTC" },
  status: { record: { domain: "ask", state: "open" }, write: { word: "Sent" } },
  actions: [
    { kind: "button", id: "assign", label: "Assign to me", onPress: () => {} },
    { kind: "menu", id: "more", label: "More actions", items: [] },
  ],
};

/** A row that uses every part with its typed value compiles. */
export const typedRow: RowProps = {
  title: "Each view is designed for the largest real issues.",
  mark: { bullet: true },
  status: { state: "saving" },
  author: { kind: "person", name: "Ada" },
  time: { relative: "2d", full: "9 December 2026, 10:00 UTC" },
  contextLines: [{ id: "shaped", label: "Shaped by:", text: "Design against the largest" }],
};

const richTitle: CardHeaderRichTitle = { words: "The title's plain words", rootRef: () => {} };

/** Only an unlinked item can own a rich title root. */
export const typedRichHeader: CardHeaderProps = {
  issue: { kind: "item", title: richTitle, headingLevel: 3 },
};

export const invalidRichTitles: readonly CardHeaderProps[] = [
  // @ts-expect-error A title cannot be a free React element.
  { issue: { kind: "item", title: free } },
  // @ts-expect-error A title cannot be an arbitrary rendering function.
  { issue: { kind: "item", title: () => free } },
  // @ts-expect-error A linked item keeps a plain-word title, not a rich root.
  { issue: { kind: "item", title: richTitle, href: "/issues/CORE-1" } },
  // @ts-expect-error An issue link cannot take the unlinked item's rich title descriptor.
  { issue: { kind: "issue", issueKey: "CORE-1", title: richTitle, href: "/issues/CORE-1" } },
];

/** Where no author is recorded, the who place holds its provenance words; words may lead an
 *  author. */
export const typedWhoForms: readonly CardHeaderProps[] = [
  { who: { words: "asked", dataAttributes: { "data-provenance": "" } } },
  { who: { author: { kind: "agent", name: "Ada" }, beforeAuthor: "Asked by ", avatar: false } },
];

export const invalidWho: readonly CardHeaderProps[] = [
  // @ts-expect-error The who place holds an author or provenance words, never both.
  { who: { author: { kind: "person", name: "Ada" }, words: "asked" } },
  // @ts-expect-error The who place holds an author or provenance words, never neither.
  { who: {} },
  // @ts-expect-error Provenance words are a string, not a free element.
  { who: { words: free } },
  // @ts-expect-error Words before the author are a string, not a free element.
  { who: { author: { kind: "person", name: "Ada" }, beforeAuthor: free } },
];

export const freeHeaderPlaces: readonly CardHeaderProps[] = [
  // @ts-expect-error A free element is no issue reference.
  { issue: free },
  // @ts-expect-error A free element is no priority and urgency.
  { urgency: free },
  // @ts-expect-error A free element is no kind.
  { kind: free },
  // @ts-expect-error A free element is no author and recipients.
  { who: free },
  // @ts-expect-error A free element is no moment.
  { time: free },
  // @ts-expect-error A free element is no record, wording or write state.
  { status: free },
  // @ts-expect-error A free element is no list of foundation acts.
  { actions: free },
  // @ts-expect-error A free element is no act of the list.
  { actions: [free] },
  // @ts-expect-error A subplace takes typed words, not a free element.
  { status: { wording: free } },
  // @ts-expect-error A status message's words are a string, not a free element.
  { status: { write: { word: free } } },
  // @ts-expect-error An issue's title is a string, not a free element.
  { issue: { kind: "item", title: free } },
];

export const foreignActions: readonly CardHeaderProps[] = [
  // @ts-expect-error An act that is neither the foundation Button nor its Menu is refused.
  { actions: [{ kind: "custom", id: "x", label: "Custom", render: () => free }] },
  // @ts-expect-error A button act draws no free content of its own.
  { actions: [{ kind: "button", id: "x", label: "Go", onPress: () => {}, children: free }] },
  // @ts-expect-error A menu item is a label and an act, not a free element.
  { actions: [{ kind: "menu", id: "x", label: "More", items: [free] }] },
];

export const freeRowParts: readonly RowProps[] = [
  // @ts-expect-error A row's title is a string, not a free element.
  { title: free },
  // @ts-expect-error A free element is no state mark, kind mark or bullet.
  { title: "Words", mark: free },
  // @ts-expect-error A free element is no row status.
  { title: "Words", status: free },
  // @ts-expect-error A free element is no author.
  { title: "Words", author: free },
  // @ts-expect-error A free element is no moment.
  { title: "Words", time: free },
  // @ts-expect-error A free element is no list of context lines.
  { title: "Words", contextLines: free },
  // @ts-expect-error A context line's text is a string, not a free element.
  { title: "Words", contextLines: [{ id: "a", text: free }] },
];
