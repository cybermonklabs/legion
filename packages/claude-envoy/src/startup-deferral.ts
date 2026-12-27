/**
 * A host throws this while it cannot tell yet where a message belongs. The message comes again, and
 * the refusal is not one of the three failures after which a notice takes a message's place.
 */
export class StartupDeferral extends Error {}
