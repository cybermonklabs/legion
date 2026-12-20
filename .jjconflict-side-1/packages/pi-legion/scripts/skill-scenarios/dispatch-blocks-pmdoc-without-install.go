// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the schema glue
// through which dispatch-blocks.go reads every request under the block schema the case's bundle
// holds, the form for a commit whose pmdoc package declares no Install: such a commit reads and
// writes by the block schema its build embeds (schema/blocks.json), which GET /api/v1/schema/blocks
// serves (SchemaJSON), and installs none from its store. dispatch-blocks-glue.ts schemaGlue selects
// this form from that declaration, and dispatch-blocks.ts buildDispatchBlocks adds it to the pmdoc
// package (`go build -overlay`); dispatch-blocks-pmdoc-with-install.go is the other form. It leaves
// out the step such a commit does not take, the install, and calls nothing.

package pmdoc

// SkillScenariosInstall installs nothing: this commit's parser reads by its embedded schema, the
// one a case served by it is staged with.
func SkillScenariosInstall(BlockSchema) error {
	return nil
}
