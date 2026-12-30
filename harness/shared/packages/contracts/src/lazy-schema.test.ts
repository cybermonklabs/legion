import { describe, expect, test } from "bun:test";
import { z } from "zod";
import { lazyList, lazySchema, lazySchemasBuilt, watchLazySchemaUses } from "./lazy-schema";

// `lazySchemasBuilt` is the whole process's record, and `bun test` runs every file of the package
// in one process, so each row names its schemas uniquely and reads what its own steps added.
function builtDuring(step: () => void): readonly string[] {
  const before = lazySchemasBuilt().length;
  step();
  return lazySchemasBuilt().slice(before);
}

const point = () => z.strictObject({ x: z.number().int(), y: z.number().int() });

describe("lazySchema", () => {
  test("builds nothing when it is defined, and its schema once at the first use", () => {
    let builds = 0;
    const built = builtDuring(() => {
      lazySchema("LazyNeverUsed", () => {
        builds += 1;
        return point();
      });
    });
    expect(built).toEqual([]);
    expect(builds).toBe(0);

    const Point = lazySchema("LazyBuiltOnce", () => {
      builds += 1;
      return point();
    });
    expect(
      builtDuring(() => {
        Point.parse({ x: 1, y: 2 });
        Point.safeParse({ x: "1" });
        void Point.shape;
      })
    ).toEqual(["LazyBuiltOnce"]);
    expect(builds).toBe(1);
    expect(builtDuring(() => Point.parse({ x: 3, y: 4 }))).toEqual([]);
  });

  test("a watch names each lazy schema a use reaches, built before it or not, and stops", () => {
    const Inner = lazySchema("LazyWatchedInner", point);
    const Outer = lazySchema("LazyWatchedOuter", () => z.object({ at: Inner }));
    const Other = lazySchema("LazyWatchedOther", point);
    Outer.parse({ at: { x: 1, y: 2 } });

    const stop = watchLazySchemaUses();
    Outer.parse({ at: { x: 3, y: 4 } });
    const plain = z.object({ inner: Inner });
    plain.parse({ inner: { x: 5, y: 6 } });
    expect(stop()).toEqual(["LazyWatchedOuter", "LazyWatchedInner"]);

    Other.parse({ x: 7, y: 8 });
    expect(stop()).toEqual(["LazyWatchedOuter", "LazyWatchedInner"]);
  });

  test("parses and refuses exactly as the schema it builds", () => {
    const eager = point();
    const lazy = lazySchema("LazyParse", point);
    for (const value of [{ x: 1, y: 2 }, { x: 1 }, { x: 1, y: 2, z: 3 }, "point", null]) {
      expect(lazy.safeParse(value)).toEqual(eager.safeParse(value));
    }
    expect(lazy.parse({ x: 1, y: 2 })).toEqual({ x: 1, y: 2 });
    expect(() => lazy.parse({ x: 1 })).toThrow(z.ZodError);
  });

  test("composes inside z.object, z.array, .optional(), .extend() and a discriminated union", () => {
    const Point = lazySchema("LazyComposed", point);
    const Circle = lazySchema("LazyCircle", () =>
      z.strictObject({ kind: z.literal("circle"), centre: Point, radius: z.number() })
    );
    const Square = lazySchema("LazySquare", () =>
      z.strictObject({ kind: z.literal("square"), corner: Point, side: z.number() })
    );

    expect(
      builtDuring(() => {
        z.object({ at: Point });
        z.array(Point);
        z.optional(Point);
      })
    ).toEqual([]);
    // zod's union reads its first option's internals as it is made (`$ZodUnion` takes
    // `options[0]._zod.run`), so a union, discriminated or not, builds that option and no other.
    expect(builtDuring(() => z.discriminatedUnion("kind", [Circle, Square]))).toEqual([
      "LazyCircle",
    ]);

    const Placed = z.object({ at: Point, path: z.array(Point) });
    expect(Placed.parse({ at: { x: 1, y: 2 }, path: [{ x: 3, y: 4 }] })).toEqual({
      at: { x: 1, y: 2 },
      path: [{ x: 3, y: 4 }],
    });
    expect(Placed.safeParse({ at: { x: 1 }, path: [] }).success).toBe(false);

    const Maybe = Point.optional();
    expect(Maybe.parse(undefined)).toBeUndefined();
    expect(Maybe.parse({ x: 5, y: 6 })).toEqual({ x: 5, y: 6 });

    const Labelled = Point.extend({ label: z.string() });
    expect(Labelled.parse({ x: 1, y: 2, label: "a" })).toEqual({ x: 1, y: 2, label: "a" });
    expect(Labelled.safeParse({ x: 1, y: 2 }).success).toBe(false);

    const Shape = z.discriminatedUnion("kind", [Circle, Square]);
    expect(Shape.parse({ kind: "square", corner: { x: 0, y: 0 }, side: 2 })).toEqual({
      kind: "square",
      corner: { x: 0, y: 0 },
      side: 2,
    });
    expect(Shape.safeParse({ kind: "triangle" }).success).toBe(false);
  });

  test("answers instanceof, in, Object.keys and a spread of its shape as the schema it builds", () => {
    const eager = point();
    const lazy = lazySchema("LazyReflection", point);
    expect(lazy instanceof z.ZodObject).toBe(true);
    expect(lazy instanceof z.ZodType).toBe(true);
    expect(lazy instanceof z.ZodString).toBe(false);
    expect(Object.getPrototypeOf(lazy)).toBe(Object.getPrototypeOf(eager));
    expect("safeParse" in lazy).toBe(true);
    expect("_zod" in lazy).toBe(true);
    expect("nothing" in lazy).toBe(false);
    expect(Object.keys(lazy).sort()).toEqual(Object.keys(eager).sort());
    expect(Object.keys({ ...lazy.shape })).toEqual(["x", "y"]);

    const Wider = z.strictObject({ ...lazy.shape, z: z.number() });
    expect(Wider.parse({ x: 1, y: 2, z: 3 })).toEqual({ x: 1, y: 2, z: 3 });
  });

  test("defers a map of fields that object schemas are built from", () => {
    const fields = lazySchema("LazyFields", () => ({ id: z.string(), count: z.number() }));
    const Row = lazySchema("LazyRow", () => z.strictObject({ ...fields, extra: z.boolean() }));
    expect(builtDuring(() => z.strictObject(fields))).toEqual([]);
    expect(Object.keys(fields)).toEqual(["id", "count"]);
    expect(Row.parse({ id: "a", count: 1, extra: true })).toEqual({
      id: "a",
      count: 1,
      extra: true,
    });
  });

  test("types the value as the schema its builder answers", () => {
    const eager = point();
    const Point = lazySchema("LazyTyped", point);
    type Same<A, B> = [A] extends [B] ? ([B] extends [A] ? true : false) : false;
    // Each line fails tsc, not this row, once the two types part ways.
    const inferred: Same<z.infer<typeof Point>, { x: number; y: number }> = true;
    const schema: Same<typeof Point, typeof eager> = true;
    expect([inferred, schema]).toEqual([true, true]);
  });

  test("refuses a builder that reads its own schema, naming the schema", () => {
    const Loop: z.ZodType = lazySchema("LazySelf", (): z.ZodType => Loop.optional());
    expect(() => Loop.parse(undefined)).toThrow(
      "lazy schema LazySelf was read while it was being built"
    );

    const First: z.ZodType = lazySchema("LazyFirst", (): z.ZodType => Second.array());
    const Second: z.ZodType = lazySchema("LazySecond", (): z.ZodType => First.optional());
    expect(() => First.parse([])).toThrow(
      "lazy schema LazyFirst was read while it was being built"
    );
  });

  test("refuses a builder whose schema zod's globalRegistry holds, naming the schema", () => {
    const described = lazySchema("LazyDescribed", () => point().describe("a point"));
    expect(() => described.parse({ x: 1, y: 2 })).toThrow(
      "lazy schema LazyDescribed answers a schema zod's globalRegistry holds"
    );
    const meta = lazySchema("LazyMeta", () => point().meta({ title: "Point" }));
    expect(() => meta.parse({ x: 1, y: 2 })).toThrow("lazy schema LazyMeta answers");
    const registered = lazySchema("LazyRegistered", () => point().register(z.globalRegistry, {}));
    expect(() => registered.parse({ x: 1, y: 2 })).toThrow("lazy schema LazyRegistered answers");

    // A schema registered inside the builder, below the one it answers, is not looked up by the
    // lazy schema's identity, so it builds.
    const fieldDescribed = lazySchema("LazyFieldDescribed", () =>
      z.object({ x: z.number().describe("across") })
    );
    expect(fieldDescribed.parse({ x: 1 })).toEqual({ x: 1 });
    expect(z.toJSONSchema(fieldDescribed)).toEqual(
      z.toJSONSchema(z.object({ x: z.number().describe("across") }))
    );
  });
});

describe("lazyList", () => {
  test("builds its list once at the first read, and reads as the native list it builds", () => {
    const specs = () =>
      [
        { name: "first", count: 1 },
        { name: "second", count: 2 },
      ] as const;
    const native = specs();
    let builds = 0;
    const list = lazyList("LazyListOfSpecs", () => {
      builds += 1;
      return specs();
    });

    // Array.isArray asks the Proxy's target, which is an array, and reaches no trap.
    expect(builtDuring(() => expect(Array.isArray(list)).toBe(true))).toEqual([]);
    expect(builds).toBe(0);

    const serialized = builtDuring(() => {
      expect(JSON.stringify(list)).toBe(JSON.stringify(native));
    });
    expect(serialized).toEqual(["LazyListOfSpecs"]);
    expect(JSON.stringify(list)).toBe('[{"name":"first","count":1},{"name":"second","count":2}]');
    expect(Object.prototype.toString.call(list)).toBe("[object Array]");
    expect(list.length).toBe(2);
    const head: unknown[] = ["head"];
    expect(head.concat(list)).toEqual(["head", ...native]);
    expect(head.concat(list)).toHaveLength(3);
    expect([...list]).toEqual([...native]);
    expect(list.map((spec) => spec.name)).toEqual(["first", "second"]);
    expect(Array.isArray(list.map((spec) => spec.count))).toBe(true);
    expect(Object.keys(list)).toEqual(["0", "1"]);
    expect(Object.entries(list)).toEqual(Object.entries(native));

    const length = Object.getOwnPropertyDescriptor(list, "length");
    expect(length).toEqual({ value: 2, writable: true, enumerable: false, configurable: false });
    expect(length).toEqual(Object.getOwnPropertyDescriptor(native, "length"));
    expect(Object.getOwnPropertyDescriptor(list, "0")).toEqual(
      Object.getOwnPropertyDescriptor(native, "0")
    );
    expect(builds).toBe(1);
  });
});
