import type { IssueDetails } from "../../api/types";
import type { IssueRoute } from "../refs/page-routes";

export interface SlotProps {
  readonly issue: IssueDetails;
  readonly route: IssueRoute;
}
