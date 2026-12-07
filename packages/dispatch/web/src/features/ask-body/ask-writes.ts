import { api } from "../../api/client";
import type { AskRead } from "../../api/types";

/** An answer recorded by Dispatch. */
export type AskAnswered = (askId: string) => void;

/** The read an ask's form makes, which every host of the ask body hands it (`inbox/AskCard.tsx`,
 *  Dashboard's items): it calls the client when it runs, so the client a test stands in for is
 *  the one called. */
export const getAskThread = (id: string): Promise<AskRead> => api.getAsk(id);
