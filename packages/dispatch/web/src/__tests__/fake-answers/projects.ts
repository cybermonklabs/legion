/**
 * Answers of the project routes: each a builder of its route's answer from overrides of a default
 * value, which `fake-server.test.ts` holds to the route's contract.
 */

import { answerBuilder } from "../fake-server";
import { emptyPage } from "../network";

/** `GET /api/v2/projects`: a page of projects, empty by default. */
export const projectsPage = answerBuilder("get", "/api/v2/projects", emptyPage);
