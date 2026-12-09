/** Object fields shared by the shape readers and the harness's readers of seed files.
 *  Importing this helper loads no contract or command. */

/** `value[name]` where `value` is an object, else undefined. */
export function member(value: unknown, name: string): unknown {
  return typeof value === "object" && value !== null ? Reflect.get(value, name) : undefined;
}
