import type { ROUTES } from "../web/src/route-data";

/** Every path of the router, the redirect's included, as a union of its literal paths. */
export type WalkRoutePath = (typeof ROUTES)[number]["paths"][number];
