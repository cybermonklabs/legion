import {
  Badge,
  Kbd,
  Listbox,
  ListboxAction,
  ListboxGroup,
  ListboxNote,
  ListboxOption,
  ListboxRow,
  ListboxSearch,
} from "@legion/design/ui";
import { useState } from "react";

export const title = "Listbox";

const APP_FLOOR = `@media (width < 80rem) and (any-pointer: coarse) {
  [data-app-floor] :is(button, input) { min-width: 44px; min-height: 44px; }
}`;

const ROWS = ["api", "docs", "web"];
const GROUPS = [
  { heading: "Actions", rows: ["Open issue", "Close issue"] },
  { heading: "Projects", rows: ["Core", "Operations"] },
];

export function Page() {
  const [active, setActive] = useState(0);
  const [picked, setPicked] = useState<string[]>(["docs"]);
  const [hit, setHit] = useState("Open issue");
  return (
    <section
      aria-labelledby="listbox-heading"
      className="flex max-w-80 flex-col gap-4"
      data-app-floor=""
    >
      <style>{APP_FLOOR}</style>
      <h1 className="text-xl font-semibold" id="listbox-heading">
        Listbox
      </h1>
      <ListboxSearch
        aria-activedescendant={`listbox-row-${active}`}
        aria-controls="listbox-rows"
        aria-label="Search labels"
        onKeyDown={(event) => {
          if (event.key === "ArrowDown") setActive((at) => (at + 1) % ROWS.length);
          if (event.key === "ArrowUp") setActive((at) => (at - 1 + ROWS.length) % ROWS.length);
        }}
      />
      <Listbox aria-label="Labels options" id="listbox-rows" multiple>
        {ROWS.map((row, at) => (
          <ListboxOption
            active={at === active}
            id={`listbox-row-${at}`}
            key={row}
            mark="box"
            onClick={() =>
              setPicked((was) =>
                was.includes(row) ? was.filter((other) => other !== row) : [...was, row]
              )
            }
            selected={picked.includes(row)}
          >
            {row}
          </ListboxOption>
        ))}
      </Listbox>
      <ListboxAction afterMark onClick={() => setPicked([])}>
        Clear labels
      </ListboxAction>
      <ListboxNote>No label matches</ListboxNote>
      <Listbox aria-label="Search results" grouped>
        {GROUPS.map(({ heading, rows }) => (
          <div key={heading}>
            <div aria-hidden="true" className="px-3 py-1 text-xs" id={`listbox-${heading}`}>
              {heading}
            </div>
            <ListboxGroup aria-labelledby={`listbox-${heading}`}>
              {rows.map((row) => (
                <ListboxRow active={row === hit} key={row} onClick={() => setHit(row)}>
                  {row}
                  <Badge>issue</Badge>
                  <Kbd>o</Kbd>
                </ListboxRow>
              ))}
            </ListboxGroup>
          </div>
        ))}
      </Listbox>
    </section>
  );
}
