/** Shape names and stack selection, without loading the shape counts or the census reader.
 *  `namedShape` reads the environment only when called. */

import { stackValue } from "./harness-stack";

/** Every shape's name, in the order `e2e/shapes.ts` lists the shapes. */
export const shapeNames = ["ci", "production", "production-10x", "empty"] as const;

export type ShapeName = (typeof shapeNames)[number];

/** Whether `name` names a shape. */
export function isShapeName(name: string): name is ShapeName {
  return (shapeNames as readonly string[]).includes(name);
}

/** The shape every stack of the run starts on, by its name. */
export const shapeVariable = "DISPATCH_E2E_SHAPE";

/** The shape `env`'s stack names in `DISPATCH_E2E_SHAPE`, or undefined where it names none. A
 *  value that is no shape's name is refused, naming the shapes. It reads the stack's own
 *  variables (`stackValue`), so a Playwright worker reads the shape its stack started on and the
 *  pool the one its caller named. */
export function namedShape(env: NodeJS.ProcessEnv = process.env): ShapeName | undefined {
  const given = (stackValue(env, shapeVariable) ?? "").trim();
  if (given === "") return undefined;
  if (!isShapeName(given)) {
    throw new Error(
      `The Dispatch e2e harness cannot start: ${shapeVariable}=${JSON.stringify(given)} names no ` +
        `shape; the shapes are ${shapeNames.join(", ")}.`
    );
  }
  return given;
}
