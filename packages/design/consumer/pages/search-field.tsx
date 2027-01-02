import { Button, SearchField } from "@legion/design/ui";
import { useState } from "react";

export const title = "Search fields";

export function Page() {
  const [words, setWords] = useState("");
  return (
    <div className="flex max-w-xl flex-col gap-4">
      <h1 className="text-xl font-semibold">Search fields</h1>
      <p role="status">Words: {words}</p>
      <SearchField
        label="Author"
        onChange={(event) => setWords(event.target.value)}
        placeholder="Author"
        value={words}
      />
      <SearchField label="Empty" placeholder="A name, a team or a role" />
      <div className="flex items-center gap-4">
        <span className="shrink-0">Shortcuts</span>
        <SearchField beside label="Filter shortcuts" placeholder="Filter" />
      </div>
      <div className="flex items-center gap-4" data-testid="row">
        <SearchField beside hint="f" inRow label="Search asks" placeholder="Search" />
        <Button variant="ghost">Close</Button>
      </div>
    </div>
  );
}
