import { RunClock } from "./clock";
import { Library } from "./library";
import { type Act, Lines, type Order, type Player } from "./lines";

const lines = new Lines();
let clock = new RunClock(0);
let library: Library | undefined;

const done = (status?: unknown): void => {
  const next = clock.next();
  lines.write({ do: "done", next, number: library?.host.notNows ?? 0, status });
};

const player: Player = {
  say: (act) => lines.write(act),
  give: (act: Act) => {
    lines.write(act);
    for (;;) {
      const order = lines.read();
      if (order === undefined) process.exit(0);
      if (order.do === "given") return order.taken;
      clock.moveTo(order.now);
      done(take(order));
    }
  },
};

function take(order: Order): unknown {
  if (order.do === "status") return library?.status();
  library?.take(order);
  return undefined;
}

const settled = (): Promise<void> => new Promise((resolve) => setImmediate(resolve));

for (let order = lines.read(); order !== undefined; order = lines.read()) {
  let status: unknown;
  if (order.do === "start") {
    clock = new RunClock(order.now);
    library = new Library(order, clock, player);
  } else if (order.do === "crash") {
    clock = new RunClock(order.now);
    library = undefined;
  } else {
    clock.moveTo(order.now);
    if (order.do === "time") while (clock.runOne()) await settled();
    else status = take(order);
  }
  await settled();
  done(status);
}
