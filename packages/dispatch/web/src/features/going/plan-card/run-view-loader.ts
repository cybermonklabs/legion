import type * as PlanCard from "./PlanCard";

export type RunViewParts = Pick<typeof PlanCard, "KeptRunLine" | "RunView" | "TurnView">;

export const importRunView = (): Promise<RunViewParts> => import("./PlanCard");
