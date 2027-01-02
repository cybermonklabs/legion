package main

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/spf13/cobra"
)

type selfRecordView struct {
	listenerwire.SessionInfo
	CredentialSession string  `json:"credential_session"`
	ReplyAddress      *string `json:"reply_address"`
	Reason            string  `json:"reason"`
}

type selfSocketView struct {
	agentsocket.Session
	SessionID         string  `json:"session_id"`
	CredentialSession string  `json:"credential_session"`
	ReplyAddress      *string `json:"reply_address"`
	Reason            string  `json:"reason"`
}

type selfUnlistedView struct {
	SessionID         string  `json:"session_id"`
	CredentialSession string  `json:"credential_session"`
	ReplyAddress      *string `json:"reply_address"`
	Reason            string  `json:"reason"`
}

func optionalText(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func runSessionView(cmd *cobra.Command, args []string) error {
	ops, err := newOps(cmd)
	if err != nil {
		return err
	}
	if self, _ := cmd.Flags().GetBool("self"); self {
		found, err := ops.ViewSelf(cmd.Context())
		if err != nil {
			return opsFailure(err)
		}
		var view any
		reply := optionalText(found.ReplyAddress)
		switch {
		case found.Socket != nil:
			view = selfSocketView{Session: *found.Socket, SessionID: found.Socket.Session, CredentialSession: found.Session, ReplyAddress: reply, Reason: found.Reason}
		case found.Record != nil:
			record := selfRecordView{SessionInfo: found.Record.Value, CredentialSession: found.Session, ReplyAddress: reply, Reason: found.Reason}
			if record.SessionID == "" {
				record.SessionID = found.Session
			}
			view = record
		default:
			view = selfUnlistedView{SessionID: found.Session, CredentialSession: found.Session, ReplyAddress: reply, Reason: found.Reason}
		}
		shownReply := found.ReplyAddress
		if shownReply == "" {
			shownReply = "none"
		}
		text := fmt.Sprintf("Session: %s\nReply address: %s\nDecided by: %s\n", found.Session, shownReply, found.Reason)
		if found.Socket != nil {
			text += fmt.Sprintf("Connected: %t\n", found.Socket.Connected)
			if found.Socket.RegistrationError != "" {
				text += "Registration error: " + found.Socket.RegistrationError + "\n"
			}
		} else if found.Record == nil {
			text += "The listener lists no record of this session.\n"
		}
		return emitValue(cmd, clikit.Composite, view, text)
	}
	record, err := ops.ViewSession(cmd.Context(), args[0])
	if err != nil {
		return opsFailure(err)
	}
	value := record.Value
	var text strings.Builder
	for _, line := range [][2]string{
		{"session_id", value.SessionID}, {"state", string(value.State)}, {"machine_id", value.MachineID}, {"host", value.Host},
		{"dir", value.Dir}, {"title", value.Title}, {"topics", strings.Join(value.Topics, ", ")}, {"roles", strings.Join(value.Roles, ", ")},
	} {
		fmt.Fprintf(&text, "%s: %s\n", line[0], line[1])
	}
	return emit(cmd, clikit.Composite, append(append([]byte{}, record.Raw...), '\n'), text.String())
}
