package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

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
		view := map[string]any{}
		if found.Record != nil {
			_ = json.Unmarshal(found.Record.Raw, &view)
		}
		if found.Socket != nil {
			socket := found.Socket
			view["session_id"], view["title"], view["machine_id"], view["dir"] = socket.Session, socket.Title, socket.MachineID, socket.Dir
			view["connected"], view["topics"], view["refused"] = socket.Connected, socket.Topics, socket.Refused
			if socket.Role != "" {
				view["role"] = socket.Role
			}
			if socket.RegistrationError != "" {
				view["registration_error"] = socket.RegistrationError
			}
		}
		if _, listed := view["session_id"]; !listed {
			view["session_id"] = found.Session
		}
		view["credential_session"] = found.Session
		view["reply_address"] = nil
		if found.ReplyAddress != "" {
			view["reply_address"] = found.ReplyAddress
		}
		view["reason"] = found.Reason
		reply := found.ReplyAddress
		if reply == "" {
			reply = "none"
		}
		text := fmt.Sprintf("Session: %s\nReply address: %s\nDecided by: %s\n", found.Session, reply, found.Reason)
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
