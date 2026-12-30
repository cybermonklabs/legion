import {
  CONTROL_ROW,
  ToolbarButton,
  type ToolbarButtonSize,
  type ToolbarButtonTone,
} from "@legion/design/ui";
import { useState } from "react";

export const title = "Toolbar buttons";

const SIZES: readonly ToolbarButtonSize[] = ["comfortable", "compact", "toolbar"];
const TONES: readonly ToolbarButtonTone[] = ["quiet", "pressed", "tint", "filled"];

export function Page() {
  const [presses, setPresses] = useState(0);
  const press = () => setPresses((count) => count + 1);
  return (
    <div className="flex flex-col gap-6">
      <h1 className="text-xl font-semibold">Toolbar buttons</h1>
      <p role="status">Presses: {presses}</p>
      {SIZES.map((size) => (
        <section aria-label={size} className="flex flex-col gap-4" key={size}>
          <h2 className="font-semibold">{size}</h2>
          <div className={CONTROL_ROW}>
            {TONES.map((tone) => (
              <ToolbarButton key={tone} label={tone} onClick={press} size={size} tone={tone} />
            ))}
          </div>
          <div className={CONTROL_ROW}>
            <ToolbarButton glyph={{ text: "+" }} label="New" onClick={press} size={size} />
            <ToolbarButton count={2} label="Filter" onClick={press} size={size} tone="tint" />
            <ToolbarButton
              count={2}
              glyph="funnel"
              glyphOnly
              label="Filter, folded"
              onClick={press}
              size={size}
            />
            <ToolbarButton glyph="dots" glyphOnly label="More" onClick={press} size={size} />
          </div>
          <div className={CONTROL_ROW}>
            <ToolbarButton aria-disabled label="Held" size={size} />
            <ToolbarButton aria-disabled label="Held, filled" size={size} tone="filled" />
            <div className="flex">
              <ToolbarButton
                joined="left"
                label="Filtered"
                onClick={press}
                size={size}
                tone="tint"
              />
              <ToolbarButton
                glyph={{ text: "×" }}
                glyphOnly
                joined="right"
                label="Clear filters"
                onClick={press}
                size={size}
                tone="tint"
              />
            </div>
          </div>
        </section>
      ))}
    </div>
  );
}
