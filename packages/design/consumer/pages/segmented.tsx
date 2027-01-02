import { type BarSize, type Segment, SegmentedControl } from "@legion/design/ui";
import { useState } from "react";

export const title = "Segmented controls";

const SIZES: readonly (BarSize | "page")[] = ["comfortable", "compact", "toolbar", "page"];

const LAYOUTS: readonly [Segment, Segment, Segment] = [
  { label: "Table", value: "table" },
  { label: "Board", value: "board" },
  { label: "Timeline", value: "timeline" },
];

const SECTIONS: readonly [Segment, Segment] = [
  { label: "All", value: "all" },
  { count: 3, label: "Blocked on you", short: "You", value: "needs-you" },
];

export function Page() {
  const [layout, setLayout] = useState("table");
  const [section, setSection] = useState("all");
  return (
    <div className="flex flex-col gap-6">
      <h1 className="text-xl font-semibold">Segmented controls</h1>
      <p role="status">
        Chosen: {layout}, {section}
      </p>
      {SIZES.map((size) => (
        <section aria-label={size} className="flex flex-col items-start gap-4" key={size}>
          <h2 className="font-semibold">{size}</h2>
          <SegmentedControl
            label={`Layout, ${size}`}
            onChange={setLayout}
            parts={LAYOUTS}
            size={size}
            value={layout}
          />
          <SegmentedControl
            label={`Section, ${size}`}
            onChange={setSection}
            parts={SECTIONS}
            size={size}
            value={section}
          />
          <SegmentedControl
            label={`Section, narrow, ${size}`}
            narrow
            onChange={setSection}
            parts={SECTIONS}
            size={size}
            value={section}
          />
        </section>
      ))}
    </div>
  );
}
