import { expect, test } from "bun:test"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { faultsOf, inWords, nextSteps, type Order, ordersFrom } from "./mod-orders"

const MORE_EVENTS = 1

const ORDERS: readonly Order[] = [
  ["B closes", "A goes to Y and its server hears of it late"],
  ["B goes to Y", "A goes to Z", "B goes to X", "A goes to Y and its mod hears of it late"],
  ["A goes to Y and its mod hears of it late", "A gets a new server", "A goes to Z"],
  [
    "B goes to Y",
    "A goes to Z",
    "A goes to X",
    "B goes to X",
    "A goes to Y and its mod hears of it late",
  ],
]

test.each(ORDERS.map((order) => [inWords(order), order] as const))(
  "each terminal has its server and its mail after this order: %s",
  async (_, order) => {
    useRowGuard(30_000)
    expect(await faultsOf([order])).toEqual([])
  },
)

test.each(nextSteps([]).map((order) => [inWords(order), order] as const))(
  "each terminal has its server and its mail after every order of two events that begins so: %s",
  async (_, order) => {
    useRowGuard(30_000)
    expect(await faultsOf(ordersFrom(order, MORE_EVENTS))).toEqual([])
  },
)
