import type { RunEvent } from "../events";
import type { Dues, Report } from "./dues";
import type { Facts } from "./facts";

/** Holds the library to some statements. It hears each event before `facts` takes it in. */
export type MakeRules = (facts: Facts, report: Report, dues: Dues) => (event: RunEvent) => void;
