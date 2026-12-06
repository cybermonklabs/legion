import { useContext } from "react";
import { heldPress } from "../../components/held-press";
import { StepButton } from "../../components/StepButton";
import { borderDefault, surfaceBg } from "../../theme/shell-classes";
import { AllInContext } from "./issues-table-columns";
import { ISSUE_ROWS_WAIT } from "./issues-table-model";

/** Start next, as a row draws it (`row`) and as the selection bar draws it. Each is held while a
 *  table action is out (`busy`). A row draws it only once every issue is in, so its form is the
 *  hover button held on `busy` alone; the bar's also waits while the listing is not all in
 *  (`AllInContext`), and says so, since Start next places an issue in Legion's whole queue. */
export function StartNextButton({
  busy,
  onClick,
  row = false,
}: {
  readonly busy: boolean;
  readonly onClick: () => void;
  readonly row?: boolean;
}) {
  const allIn = useContext(AllInContext);
  return row ? (
    <button
      className={`rounded-md border px-2 py-0.5 text-xs whitespace-nowrap opacity-0 group-hover:opacity-100 focus:opacity-100 ${borderDefault} ${surfaceBg}`}
      {...heldPress(busy, onClick)}
      type="button"
    >
      Start next
    </button>
  ) : (
    <StepButton ariaDisabled={busy || !allIn} onClick={onClick} size="compact">
      Start next{allIn ? null : ` ${ISSUE_ROWS_WAIT}`}
    </StepButton>
  );
}
