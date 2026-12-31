package going

import (
	"fmt"
)

func goingCatalogueDescription() string {
	return fmt.Sprintf("The catalogue of operations an agent may propose on Dispatch's graph: every tool spec agents operate Dispatch with that writes but %s, and not dispatch_architecture_sync, whose route only /api/v2 serves, each carried whole - its own name, its own description, the arguments it takes with an example call, the rows of this table it writes, and the graph relations its verbs write. It leaves them out on purpose: %s. The catalogue is a list read whole, so the route takes no query and serves no page. An action the catalogue does not hold is no action at all: nothing serves it.",
		goingToolsLeftOutNames(), goingToolsLeftOutReasons())
}
