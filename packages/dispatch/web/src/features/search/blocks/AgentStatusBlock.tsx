import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import type { ReactNode } from "react";

import {
  TableBody,
  TableCell,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "../../../components/TableShell";
import { type BlockOf, cellText } from "./block-cells";

export function AgentStatusBlock({
  block,
}: {
  readonly block: BlockOf<"agent_status">;
}): ReactNode {
  return (
    <div data-testid="going-block-agents">
      <TableShell label={block.title === "" ? "Agents" : block.title} size="dense">
        <TableHead>
          <TableHeadCell>Agent</TableHeadCell>
          <TableHeadCell>State</TableHeadCell>
          <TableHeadCell>{DISPATCH_NAMES.open_asks}</TableHeadCell>
          <TableHeadCell>Last active</TableHeadCell>
        </TableHead>
        <TableBody>
          {block.rows.map((row) => {
            const session = cellText(row.session_id);
            return (
              <TableRow data-session={session} data-testid="going-block-agent" key={session}>
                <TableCell>{cellText(row.title) || session}</TableCell>
                <TableCell>{cellText(row.state)}</TableCell>
                <TableCell data-testid="going-block-agent-asks">
                  {cellText(row.open_asks)}
                </TableCell>
                <TableCell>{cellText(row.last_activity)}</TableCell>
              </TableRow>
            );
          })}
        </TableBody>
      </TableShell>
    </div>
  );
}
