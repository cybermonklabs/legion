import type { ROUTES } from "../web/src/route-data";

export type WalkRoutePath = (typeof ROUTES)[number]["paths"][number];
