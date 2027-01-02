import { ACTIVITY_PATH } from "../../lib/app-route-paths";

export interface ActivityView {
  readonly label: string;
  readonly name: string;
  readonly path: string;
}

export const ACTIVITY_VIEWS: readonly ActivityView[] = [
  { label: "Stuck work", name: "stuck", path: ACTIVITY_PATH },
];
