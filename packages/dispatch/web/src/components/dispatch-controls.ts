/**
 * Dispatch's own controls, each writing a `data-control` outside the package's shared
 * vocabulary. The values are the attribute's spelling, fixed for every selector that reads it.
 */
export const DISPATCH_CONTROL = Object.freeze({ peoplePicker: "people-picker" } as const);
