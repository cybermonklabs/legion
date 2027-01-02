import { type ReactNode, useState } from "react";
import { DIALOG_SCOPE, useKeymap } from "../../hooks/keymap";
import { usePageAddress } from "../../lib/page-address";
import { EarlyDialog } from "../shell/EarlyDialog";
import { type EarlyWords, NOTHING_SAID, type SayEarly, useEarlyWords } from "../shell/early-words";
import { type Opening, readOpening } from "./opening";
import { loadSearchPalette, useSearchPalette } from "./search-palette-store";
import { useBarScope } from "./useBarScope";

export function ShellSearch({ onClose, open }: { onClose: () => void; open: boolean }): ReactNode {
  const parts = useSearchPalette();
  const address = usePageAddress();
  const [words, say] = useEarlyWords(open);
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
      load={loadSearchPalette}
      name="Search"
      onClose={onClose}
      onEnter={() => say({ entered: true })}
      placeholder="Search Dispatch"
      say={say}
      type="search"
      width="2xl"
      words={words}
    >
      {header}
    </EarlyDialog>
  );
}
