import { Button, PaletteScope } from "@legion/design/ui";
import { useState } from "react";

export const title = "Compact buttons";

const PALETTE = `[data-palette="sample"] {
  --color-surface: var(--color-page-paper);
  --color-surface-hover: var(--color-page-mark);
  --color-border-strong: var(--color-page-hair);
  --color-text: var(--color-page-ink);
  --color-success: var(--color-page-passed);
  --color-danger: var(--color-page-failed);
}`;

function Acts({ onPress, pending }: { onPress: (act: string) => void; pending: boolean }) {
  return (
    <>
      <Button onClick={() => onPress("Accept")} pending={pending} variant="compact-success">
        Accept
      </Button>
      <Button onClick={() => onPress("Edit")} pending={pending} variant="compact">
        Edit
      </Button>
      <Button onClick={() => onPress("Reject")} pending={pending} variant="compact-danger">
        Reject
      </Button>
    </>
  );
}

export function Page() {
  const [pressed, setPressed] = useState("nothing");
  const [pending, setPending] = useState(false);
  return (
    <div className="flex max-w-md flex-col items-start gap-8 text-sm">
      <style>{PALETTE}</style>
      <h1 className="text-xl font-semibold">{title}</h1>
      <div className="flex h-9 items-center gap-2 md:h-7" data-row="theme">
        <Acts onPress={setPressed} pending={pending} />
      </div>
      <div className="flex h-9 items-center gap-2 md:h-7" data-row="palette">
        <PaletteScope name="sample">
          <Acts onPress={setPressed} pending={pending} />
        </PaletteScope>
      </div>
      <Button onClick={() => setPending(true)}>Hold them</Button>
      <p role="status">Pressed: {pressed}</p>
    </div>
  );
}
