// image-output implements the native image archive action and its required output test.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/imageoutput"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "image-output:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || (args[0] != "build" && args[0] != "verify") {
		return fmt.Errorf("usage: image-output (build | verify) --archive PATH --identity PATH [build inputs]")
	}
	mode := args[0]
	f := flag.NewFlagSet(mode, flag.ContinueOnError)
	var o imageoutput.BuildOptions
	f.StringVar(&o.Archive, "archive", "", "declared image archive")
	f.StringVar(&o.Identity, "identity", "", "declared image identity")
	if mode == "build" {
		f.StringVar(&o.Root, "root", "", "checkout's .bazelrc")
		f.StringVar(&o.File, "file", "", "image Dockerfile")
		f.StringVar(&o.BuildkitWorkflow, "buildkit-workflow", "", "workflow carrying the BuildKit pin")
		f.StringVar(&o.BaseArchive, "base-archive", "", "optional base image archive")
		f.StringVar(&o.BaseIdentity, "base-identity", "", "optional base image identity")
	}
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 0 || o.Archive == "" || o.Identity == "" {
		return fmt.Errorf("%s requires --archive and --identity and no positional arguments", mode)
	}
	if mode == "verify" {
		_, err := imageoutput.Verify(o.Archive, o.Identity)
		return err
	}
	if o.Root == "" || o.File == "" || o.BuildkitWorkflow == "" || (o.BaseArchive == "") != (o.BaseIdentity == "") {
		return fmt.Errorf("build requires --root, --file and --buildkit-workflow, and paired base inputs")
	}
	return imageoutput.Build(o)
}
