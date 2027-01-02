package main

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/spf13/cobra"
)

const outcomeUnknown = 75

const thisMachineHelp = "ENVOY_MACHINE_ID, else HOSTNAME, else the host name"

func listFilterFlags(cmd *cobra.Command) {
	cmd.Flags().String("machine", "", "Select sessions on this machine ID; otherwise list every machine")
	cmd.Flags().Bool("local", false, "Select sessions on this machine: "+thisMachineHelp)
	cmd.Flags().String("dir", "", "Select sessions whose working directory contains this text")
	cmd.Flags().String("title", "", "Select sessions whose title contains this text")
	cmd.Flags().Bool("untitled", false, "Accepted for the shape of session broadcast; untitled sessions are listed with it and without it")
	cmd.Flags().Bool("subagents", false, "Include subagent sessions")
}

func broadcastFilterFlags(cmd *cobra.Command) {
	cmd.Flags().String("machine", "", "Select sessions on this machine ID; otherwise this machine")
	cmd.Flags().Bool("local", false, "Select sessions on this machine, the default: "+thisMachineHelp)
	cmd.Flags().Bool("all-machines", false, "Select sessions on every machine")
	cmd.Flags().String("dir", "", "Select sessions whose working directory contains this text")
	cmd.Flags().String("title", "", "Select sessions whose title contains this text")
	cmd.Flags().Bool("untitled", false, "Include untitled sessions")
}

func messageFlags(cmd *cobra.Command) {
	cmd.Flags().String("message", "", "Message text, available outside an agent session")
	cmd.Flags().String("message-file", "", "Read message from PATH, or from stdin with -")
}

func messageFlagDetails() map[string]clikit.FlagDetails {
	return map[string]clikit.FlagDetails{
		"message":      {FileForm: "--message-file PATH|-"},
		"message-file": {FileForm: "PATH or - for stdin"},
	}
}

func sendFlagDetails() map[string]clikit.FlagDetails {
	details := messageFlagDetails()
	details["urgency"] = clikit.FlagDetails{Values: urgencies}
	details["expects-reply"] = clikit.FlagDetails{Values: replyExpectations}
	return details
}

var (
	urgencies         = []string{"low", "med", "high", "blocking"}
	replyExpectations = []string{"false", "optional", "required"}
)

func messageFieldFlags(cmd *cobra.Command) {
	cmd.Flags().String("in-reply-to", "", "ID of the message this one answers")
	cmd.Flags().String("supersedes", "", "ID of an earlier message this one replaces")
	cmd.Flags().String("urgency", "", "How urgent the message is")
	cmd.Flags().String("expects-reply", "", "Whether the sender expects a reply")
	cmd.Flags().Int64("expires-at", 0, "When the message expires, in milliseconds since 1970 (UTC)")
}

func messageFieldProblems(cmd *cobra.Command) []string {
	var problems []string
	if urgency, _ := cmd.Flags().GetString("urgency"); cmd.Flags().Changed("urgency") && !slices.Contains(urgencies, urgency) {
		problems = append(problems, "--urgency must be one of "+strings.Join(urgencies, ", ")+".")
	}
	if reply, _ := cmd.Flags().GetString("expects-reply"); cmd.Flags().Changed("expects-reply") && !slices.Contains(replyExpectations, reply) {
		problems = append(problems, "--expects-reply must be one of "+strings.Join(replyExpectations, ", ")+".")
	}
	return problems
}

func messageFields(cmd *cobra.Command, text, key string) envoyops.Message {
	m := envoyops.Message{Text: text, IdempotencyKey: key}
	flagText := func(name string) *string {
		if !cmd.Flags().Changed(name) {
			return nil
		}
		value, _ := cmd.Flags().GetString(name)
		return &value
	}
	m.InReplyTo, m.Supersedes, m.Urgency = flagText("in-reply-to"), flagText("supersedes"), flagText("urgency")
	if reply := flagText("expects-reply"); reply != nil {
		m.ExpectsReply = json.RawMessage(strconv.Quote(*reply))
		if *reply == "false" {
			m.ExpectsReply = json.RawMessage("false")
		}
	}
	if cmd.Flags().Changed("expires-at") {
		at, _ := cmd.Flags().GetInt64("expires-at")
		m.ExpiresAt = &at
	}
	return m
}

func configFlag(cmd *cobra.Command) {
	cmd.Flags().String("config", "", "Read this one settings file in place of the settings chain")
}

func filterProblems(cmd *cobra.Command) []string {
	machine, _ := cmd.Flags().GetString("machine")
	allMachines, _ := cmd.Flags().GetBool("all-machines")
	local, _ := cmd.Flags().GetBool("local")
	switch {
	case cmd.Flags().Changed("machine") && strings.TrimSpace(machine) == "":
		return []string{"--machine needs a machine ID."}
	case machine != "" && allMachines:
		return []string{"Choose --machine or --all-machines."}
	case local && machine != "":
		return []string{"Choose --local or --machine."}
	case local && allMachines:
		return []string{"Choose --local or --all-machines."}
	}
	return nil
}

func listArgs(cmd *cobra.Command, _ []string) error {
	problems := filterProblems(cmd)
	limit, _ := cmd.Flags().GetInt("limit")
	if limit < 1 || limit > 1000 {
		problems = append(problems, "--limit must be between 1 and 1000.")
	}
	return usageProblems(problems)
}

func inboxArgs(cmd *cobra.Command, _ []string) error {
	limit, _ := cmd.Flags().GetInt("limit")
	if limit < 1 || limit > 50 {
		return clikit.Usage("--limit must be between 1 and 50.")
	}
	return nil
}

func bodyProblems(cmd *cobra.Command, required bool) []string {
	message, _ := cmd.Flags().GetString("message")
	file, _ := cmd.Flags().GetString("message-file")
	if cmd.Flags().Changed("message") && cmd.Flags().Changed("message-file") || required && message == "" && file == "" {
		return []string{"Supply the body with exactly one of --message or --message-file."}
	}
	return nil
}

func messageArgs(cmd *cobra.Command, _ []string) error {
	problems := append(bodyProblems(cmd, true), messageFieldProblems(cmd)...)
	if cmd.Flags().Changed("payload-json") {
		payload, _ := cmd.Flags().GetString("payload-json")
		if !json.Valid([]byte(payload)) {
			problems = append(problems, "--payload-json must contain valid JSON.")
		}
	}
	return usageProblems(problems)
}

func broadcastArgs(cmd *cobra.Command, _ []string) error {
	dryRun, _ := cmd.Flags().GetBool("dry-run")
	return usageProblems(append(filterProblems(cmd), bodyProblems(cmd, !dryRun)...))
}

func usageProblems(problems []string) error {
	if len(problems) > 0 {
		return clikit.Usage(problems...)
	}
	return nil
}
