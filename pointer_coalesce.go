package kvm

import (
	"github.com/jetkvm/kvm/internal/hidrpc"
)

// resolveInputBatch returns the messages to process for one queue wakeup.
//
// Absolute pointer reports (TypePointerReport) carry a full cursor position:
// when the input queue backs up, intermediate positions are stale and only
// the latest matters. So everything currently queued is drained and runs of
// pointer frames that share the same button state are collapsed to their last
// frame, making the guest cursor land on the freshest position instead of
// replaying the backlog.
//
// Button transitions are never dropped: a frame whose buttons differ from the
// previous frame's buttons ends the current run and starts a new one (the
// previous run is flushed first) - a click is press+release, and collapsing
// both would lose it. Non-pointer frames (wheel, relative mouse) pass through
// untouched in arrival order and flush the pending candidate, keeping strict
// ordering for everything except stale absolute positions.
func resolveInputBatch(queue <-chan hidQueueMessage, msg hidQueueMessage) []hidQueueMessage {
	if len(msg.Data) == 0 || hidrpc.MessageType(msg.Data[0]) != hidrpc.TypePointerReport {
		return []hidQueueMessage{msg}
	}
	batch := append([]hidQueueMessage{msg}, drainHidQueue(queue)...)
	return collapsePointerBatch(batch)
}

// drainHidQueue moves every message currently in the queue into a batch.
func drainHidQueue(queue <-chan hidQueueMessage) []hidQueueMessage {
	batch := make([]hidQueueMessage, 0, 16)
	for {
		select {
		case msg := <-queue:
			batch = append(batch, msg)
		default:
			return batch
		}
	}
}

// collapsePointerBatch keeps only the latest pointer frame of each run of
// frames sharing the same button state; every other frame passes through.
func collapsePointerBatch(batch []hidQueueMessage) []hidQueueMessage {
	out := make([]hidQueueMessage, 0, len(batch))
	var candidate *hidQueueMessage
	var candidateButtons uint8

	flush := func() {
		if candidate != nil {
			out = append(out, *candidate)
			candidate = nil
		}
	}

	for _, msg := range batch {
		if len(msg.Data) == 0 || hidrpc.MessageType(msg.Data[0]) != hidrpc.TypePointerReport {
			flush()
			out = append(out, msg)
			continue
		}

		var m hidrpc.Message
		if err := hidrpc.Unmarshal(msg.Data, &m); err != nil {
			flush()
			out = append(out, msg) // let the consumer log the malformed frame
			continue
		}
		report, err := m.PointerReport()
		if err != nil {
			flush()
			out = append(out, msg)
			continue
		}

		if candidate != nil && report.Button == candidateButtons {
			*candidate = msg // superseded: only the latest position matters
			continue
		}
		flush()
		next := msg
		candidate = &next
		candidateButtons = report.Button
	}
	flush()
	return out
}