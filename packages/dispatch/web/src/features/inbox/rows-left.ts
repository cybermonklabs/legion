import { createContext } from "react";

const NO_ROWS_LEFT: ReadonlySet<string> = new Set();

export const RowsLeftContext = createContext<ReadonlySet<string>>(NO_ROWS_LEFT);
