import { type ReactNode, useState } from "react";

import { usePageAddress } from "../../lib/page-address";
import { useDialogParts } from "../shell/dialog-parts-store";
import { EarlyDialog } from "../shell/EarlyDialog";
import { type EarlyWords, NOTHING_SAID, type SayEarly, useEarlyWords } from "../shell/early-words";
import { DIALOG_SCOPE, useKeymap } from "../shell/keymap";
import { type Opening, readOpening } from "./opening";
import { useBarScope } from "./useBarScope";

export function ShellSearch({ onClose, open }: { onClose: () => void; open: boolean }): ReactNode {
  const parts = useDialogParts();
  const address = usePageAddress();
  const [words, say] = useEarlyWords();
  const [openedAt, setOpenedAt] = useState<Opening>();
  if (open !== (openedAt !== undefined)) {
    setOpenedAt(open ? readOpening(address) : undefined);
    say(NOTHING_SAID);
  }
  useKeymap(
    DIALOG_SCOPE,
    open
      ? [
          {
            effect: "moves the reader",
            id: "search-close",
            inEditable: true,
            keys: "$mod+k",
            label: "Close search",
            run: onClose,
          },
        ]
      : []
  );
  if (parts !== undefined) {
    return <parts.SearchPalette early={words} onClose={onClose} openedAt={openedAt} />;
  }
  return openedAt === undefined ? null : (
    <WaitingSearch onClose={onClose} openedAt={openedAt} say={say} words={words} />
  );
}

function WaitingSearch({
  onClose,
  openedAt,
  say,
  words,
}: {
  onClose: () => void;
  openedAt: Opening;
  say: SayEarly;
  words: EarlyWords;
}): ReactNode {
  const { header } = useBarScope("", openedAt);
  return (
    <EarlyDialog
      bar
      field="Search"
      name="Search"
      onClose={onClose}
      onEnter={() => say({ entered: true })}
      placeholder="Search Dispatch"
      say={say}
      type="search"
      words={words}
    >
      {header}
    </EarlyDialog>
  );
}
