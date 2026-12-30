import { Button, GrowingTextarea, PaletteScope } from "@legion/design/ui";
import { type CSSProperties, useState } from "react";

export const title = "Growing text areas";

const PALETTE = `[data-palette="sample"] {
  --color-surface-recessed: var(--color-attention-tint);
  --color-empty-state: var(--color-attention-text);
}`;

const lines = (count: number) =>
  Array.from({ length: count }, (_, index) => `Line ${index + 1}`).join("\n");

export function Page() {
  const [words, setWords] = useState("");
  const [refused, setRefused] = useState(false);
  return (
    <div className="flex max-w-xl flex-col gap-4">
      <style>{PALETTE}</style>
      <h1 className="text-xl font-semibold">Growing text areas</h1>
      <div className="flex gap-2">
        <Button onClick={() => setWords(lines(3))}>Set three lines</Button>
        <Button onClick={() => setWords(lines(8))}>Set eight lines</Button>
        <Button onClick={() => setRefused(true)}>Refuse the notes</Button>
      </div>
      <div className="flex flex-col gap-2">
        <label htmlFor="sample">Notes in a palette of their own</label>
        <PaletteScope name="sample">
          <GrowingTextarea id="sample" placeholder="What changed" />
        </PaletteScope>
      </div>
      <div style={{ "--growing-limit": "96px" } as CSSProperties}>
        <GrowingTextarea label="Notes where there is little room" />
      </div>
      <div style={{ "--growing-start": "96px" } as CSSProperties}>
        <GrowingTextarea label="Notes that start taller" />
      </div>
      <div style={{ "--growing-start-lines": 3 } as CSSProperties}>
        <GrowingTextarea label="Notes that start at three lines" />
      </div>
      <GrowingTextarea defaultValue={lines(3)} label="Notes that open with a draft" />
      <div className="flex rounded-md border border-border p-2 text-lg focus-within:border-focus">
        <GrowingTextarea focusShownBy="container" label="Notes in a line of its own look" />
      </div>
      <div style={{ "--growing-pad": "1px", "--growing-focus-offset": "-1px" } as CSSProperties}>
        <GrowingTextarea focusShownBy="container" label="Notes as high as their lines" />
      </div>
      <div className="h-screen rounded-md bg-surface-hover" />
      <div className="flex flex-col gap-2">
        <label htmlFor="notes">Notes</label>
        <GrowingTextarea
          aria-describedby="notes-help"
          aria-invalid={refused || undefined}
          id="notes"
          onChange={(event) => setWords(event.target.value)}
          placeholder="What changed"
          value={words}
        />
        <p className="text-xs text-text-muted" id="notes-help">
          One line at first. It grows with its words, up to 40% of the window.
        </p>
      </div>
    </div>
  );
}
