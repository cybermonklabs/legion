import {
  Button,
  CONTROL_ROW,
  Field,
  GrowingTextarea,
  InlineTextarea,
  Input,
} from "@legion/design/ui";
import { useState } from "react";

export const title = "Text fields";

const APP_FLOOR = `@media (width < 80rem) {
  [data-app-floor] textarea { font-size: 1rem; }
}
@media (width < 80rem) and (any-pointer: coarse) {
  [data-app-floor] textarea { min-width: 44px; min-height: 44px; }
}`;

const SIZES = [
  ["small", "text-sm focus-within:bg-surface-hover", "container"],
  ["large", "text-xl font-semibold", "outline"],
] as const;

const SHORT = "Ship it";
const LONG =
  "Ship the weekly report to everyone who follows the release, with a link to https://example.com/reports/thisweeksreportwithnoplacetobreak";

const takeFocus = (node: HTMLTextAreaElement | null) => node?.focus();

function WordsInPlace({
  focusShownBy,
  look,
  size,
}: {
  readonly focusShownBy: "container" | "outline";
  readonly look: string;
  readonly size: string;
}) {
  const [editing, setEditing] = useState(false);
  const [words, setWords] = useState("Ship the weekly report");
  return (
    <div className="flex items-baseline gap-2">
      <span aria-hidden="true">1</span>
      <div className={`min-w-0 flex-1 ${look}`} data-testid={`${size}-words`}>
        {editing ? (
          <InlineTextarea
            focusShownBy={focusShownBy}
            label={`The ${size} words`}
            onBlur={() => setEditing(false)}
            onChange={(event) => setWords(event.currentTarget.value)}
            ref={takeFocus}
            value={words}
          />
        ) : (
          words
        )}
      </div>
      <Button onClick={() => setEditing(true)}>{`Edit the ${size} words`}</Button>
    </div>
  );
}

function WordsOfItsOwn() {
  const [words, setWords] = useState(SHORT);
  return (
    <InlineTextarea
      focusShownBy="outline"
      label="Words of its own"
      onChange={(event) => setWords(event.currentTarget.value)}
      placeholder="Write the name of the weekly report"
      value={words}
    />
  );
}

function WordsFromOutside() {
  const [words, setWords] = useState(SHORT);
  const [wide, setWide] = useState(false);
  return (
    <>
      <div className={CONTROL_ROW}>
        <Button onClick={() => setWords(LONG)}>Long words</Button>
        <Button onClick={() => setWords(SHORT)}>Short words</Button>
        <Button onClick={() => setWide((was) => !was)}>Change the width</Button>
      </div>
      <div className={`text-sm ${wide ? "w-80" : "w-40"}`}>
        <InlineTextarea
          focusShownBy="outline"
          label="Words from outside"
          onChange={(event) => setWords(event.currentTarget.value)}
          value={words}
        />
      </div>
      <div
        className={`text-sm break-words whitespace-pre-wrap ${wide ? "w-80" : "w-40"}`}
        data-testid="plain-words"
      >
        {words}
      </div>
    </>
  );
}

export function Page() {
  return (
    <div className="flex flex-col gap-6" data-app-floor="">
      <style>{APP_FLOOR}</style>
      <h1 className="text-xl font-semibold">Text fields</h1>
      {SIZES.map(([size, look, focusShownBy]) => (
        <WordsInPlace focusShownBy={focusShownBy} key={size} look={look} size={size} />
      ))}
      <WordsFromOutside />
      <div className="w-40 text-sm">
        <WordsOfItsOwn />
      </div>
      <div className="flex max-w-sm flex-col gap-2">
        <label htmlFor="report-notes">Notes on the report</label>
        <GrowingTextarea id="report-notes" />
      </div>
      <div className="max-w-sm" data-testid="hidden-label">
        <Field label="Search the reports" labelHidden>
          <Input placeholder="Search" type="search" />
        </Field>
      </div>
    </div>
  );
}
