import { afterEach, describe, expect, test } from "bun:test";

import { cpuListText, pairCpus, pairCpusVariable } from "../pair-cpus";

const before = process.env[pairCpusVariable];
afterEach(() => {
  if (before === undefined) delete process.env[pairCpusVariable];
  else process.env[pairCpusVariable] = before;
});

const placementOf = (value: string) => {
  process.env[pairCpusVariable] = value;
  return () => pairCpus();
};

describe("DISPATCH_E2E_PAIR_CPUS", () => {
  test("places nothing where it is unset or empty", () => {
    delete process.env[pairCpusVariable];
    expect(pairCpus()).toBeUndefined();
    process.env[pairCpusVariable] = " ";
    expect(pairCpus()).toBeUndefined();
  });

  // The refusals below stop before the core check, which reads the machine's CPU topology.
  test("refuses a value that does not name all five sets", () => {
    expect(placementOf("2-3/4-5/6/7")).toThrow("not auto or <selected>/<control>");
  });

  test("refuses browsers or servers of unequal size", () => {
    expect(placementOf("2-3/4-7/8/9/10-11")).toThrow("the browsers hold 2 and 4 CPUs");
    expect(placementOf("2-3/4-5/6/7-8/10-11")).toThrow("the servers 1 and 2");
  });

  test("refuses a CPU in two sets", () => {
    expect(placementOf("2-3/3-4/6/7/10-11")).toThrow("CPU 3 is in two sets");
  });

  test("refuses a list that is not CPUs and ranges", () => {
    expect(placementOf("2-3/x/6/7/10-11")).toThrow('"x" is not a CPU or a range');
    expect(placementOf("3-2/4-5/6/7/10-11")).toThrow('"3-2" runs backwards');
  });
});

test("writes a CPU list as the sorted list a process's placement reads as", () => {
  expect(cpuListText("5,1-3,2")).toBe("1,2,3,5");
});
