import { StepButton } from "../../components/StepButton";
import { borderDefault, surfaceBg } from "../../theme/shell-classes";
import { ISSUE_ROWS_WAIT } from "./issues-table-model";

/** The row and selection bar share the same action label, completeness hold and press behavior. */
export function StartNextButton({
  busy,
  everyRowIn,
  onClick,
  row = false,
}: {
  readonly busy: boolean;
  readonly everyRowIn: boolean;
  readonly onClick: () => void;
  readonly row?: boolean;
}) {
  return (
    <StepButton
      ariaDisabled={busy || !everyRowIn}
      className={
        row
          ? `rounded-md border px-2 py-0.5 text-xs whitespace-nowrap opacity-0 group-hover:opacity-100 focus:opacity-100 ${borderDefault} ${surfaceBg}`
          : undefined
      }
      onClick={onClick}
      size="compact"
    >
      Start next{everyRowIn ? null : ` ${ISSUE_ROWS_WAIT}`}
    </StepButton>
  );
}
