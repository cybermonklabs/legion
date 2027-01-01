import { nextSteps, type Order, playsOrders, playsPartOfAllOrders } from "./mod-orders"

const ORDERS: readonly Order[] = [
  ["B closes", "A goes to Y and its server hears of it late"],
  ["B goes to Y", "A goes to Z", "B goes to X", "A goes to Y and its mod hears of it late"],
  ["B goes to Y", "A goes to Z", "B goes to X", "A goes to Y and its server hears of it late"],
  ["A goes to Y and its mod hears of it late", "A gets a new server", "A goes to Z"],
  ["B goes to Y and its mod hears of it late", "B goes to X", "A goes to Y"],
  ["A goes to Y", "A gets a new mod"],
  [
    "A goes to Y and its mod hears of it late",
    "B goes to Z and its server hears of it late",
    "B gets a new mod",
  ],
  [
    "B goes to Y",
    "A goes to Z",
    "A goes to X",
    "B goes to X",
    "A goes to Y and its mod hears of it late",
  ],
]

playsOrders([...nextSteps([]), ...ORDERS])
playsPartOfAllOrders(0)
