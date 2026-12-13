import { Row, RowGrid, RowState, RowWords } from "@legion/design";
import { textMutedOnCanvas } from "@legion/design/theme/classes";
import { borderDefault, card, textPrimaryOnCanvas } from "@legion/design/theme/shell-classes";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { buildMachinePath } from "../../refs/routes";
import { type MachineSummary, sessionCountSentence } from "../machine-model";

/** The machines a live session names, one row each, each a link to its machine's page. */
export function MachineList({ machines }: { machines: readonly MachineSummary[] }): ReactNode {
  return (
    <ul className="space-y-2" data-testid="machine-list">
      {machines.map((machine) => (
        <li
          className={`rounded-card border ${card} ${borderDefault}`}
          data-in-tmux={machine.inTmux}
          data-machine={machine.host}
          data-sessions={machine.sessions}
          data-testid="machine-row"
          key={machine.host}
        >
          <Row>
            <Link className="flex w-full flex-col px-3 py-2" to={buildMachinePath(machine.host)}>
              <RowGrid>
                <RowWords className={`break-words font-medium ${textPrimaryOnCanvas}`}>
                  {machine.host}
                </RowWords>
                <RowState className={`type-meta ${textMutedOnCanvas}`}>
                  {sessionCountSentence(machine)}
                </RowState>
              </RowGrid>
            </Link>
          </Row>
        </li>
      ))}
    </ul>
  );
}
