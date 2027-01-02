package nodes

import "reflect"

func named[T any](name string) (string, reflect.Type) { return name, reflect.TypeFor[T]() }

// SchemaName is the type's name in the published description.
func (Author) SchemaName() (string, reflect.Type) { return named[Author]("NodeAuthor") }

// SchemaName is the type's name in the published description.
func (Document) SchemaName() (string, reflect.Type) { return named[Document]("NodeDocument") }

// SchemaName is the type's name in the published description.
func (Constraint) SchemaName() (string, reflect.Type) { return named[Constraint]("NodeConstraint") }

// SchemaName is the type's name in the published description.
func (Lens) SchemaName() (string, reflect.Type) { return named[Lens]("NodeLens") }

// SchemaName is the type's name in the published description.
func (LensKind) SchemaName() (string, reflect.Type) { return named[LensKind]("NodeLensKind") }

// SchemaName is the type's name in the published description.
func (LensFinding) SchemaName() (string, reflect.Type) { return named[LensFinding]("NodeLensFinding") }

// SchemaName is the type's name in the published description.
func (LensRisk) SchemaName() (string, reflect.Type) { return named[LensRisk]("NodeLensRisk") }

// SchemaName is the type's name in the published description.
func (Risk) SchemaName() (string, reflect.Type) { return named[Risk]("NodeRisk") }

// SchemaName is the type's name in the published description.
func (Finding) SchemaName() (string, reflect.Type) { return named[Finding]("NodeFinding") }

// SchemaName is the type's name in the published description.
func (Decision) SchemaName() (string, reflect.Type) { return named[Decision]("NodeDecision") }

// SchemaName is the type's name in the published description.
func (Decider) SchemaName() (string, reflect.Type) { return named[Decider]("NodeDecider") }

// SchemaName is the type's name in the published description.
func (Reading) SchemaName() (string, reflect.Type) { return named[Reading]("NodeReading") }

// SchemaName is the type's name in the published description.
func (Named) SchemaName() (string, reflect.Type) { return named[Named]("NodeIdentity") }

// SchemaName is the type's name in the published description.
func (Issue) SchemaName() (string, reflect.Type) { return named[Issue]("NodeIssue") }

// SchemaName is the type's name in the published description.
func (Block) SchemaName() (string, reflect.Type) { return named[Block]("NodeBlock") }

// SchemaName is the type's name in the published description.
func (Ask) SchemaName() (string, reflect.Type) { return named[Ask]("NodeAsk") }
