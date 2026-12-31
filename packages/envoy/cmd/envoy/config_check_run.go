package main

import (
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/spf13/cobra"
)

func runConfigCheck(cmd *cobra.Command, _ []string) error {
	out, err := configOutput(cmd)
	if err != nil {
		return err
	}
	check, err := envoyops.CheckConfig(configOps(cmd))
	if err != nil {
		return configProblem(err)
	}
	if !check.Passed {
		noun := "checks"
		if len(check.Reasons) == 1 {
			noun = "check"
		}
		return clikit.Failure(clikit.Problem{
			Code:     "CONFIG_INVALID",
			Detail:   fmt.Sprintf("%s did not pass %d %s of envoy.json", check.Path, len(check.Reasons), noun),
			Applied:  clikit.AppliedNo,
			Problems: check.Reasons,
		})
	}
	body, err := json.Marshal(check)
	if err != nil {
		return err
	}
	return out.Write(cmd.OutOrStdout(), clikit.Check, append(body, '\n'), check.Path+": passed\n")
}
