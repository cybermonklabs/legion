import type { IssueDetails } from "@legion/contracts";
import type { IssueRoute } from "../refs/page-routes";

export interface SlotProps {
  readonly issue: IssueDetails;
  readonly route: IssueRoute;
}
