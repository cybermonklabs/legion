/**
 * Answers of the agent registry's routes: each a builder of its route's answer from overrides of
 * a default value, which `fake-server.test.ts` holds to the route's contract.
 */

import { answerBuilder } from "../fake-server";
import { emptyPage } from "../network";

/** `GET /api/v2/agents`: the registry's page, no session listed by default; a test lists its
 *  sessions in `items` (`search-fixture.ts`'s `plannerAgent`) and their count in `total`. */
export const agentsPage = answerBuilder("get", "/api/v2/agents", emptyPage);
