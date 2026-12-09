package kvm

import (
	"encoding/binary"
	"testing"

	"github.com/jetkvm/kvm/internal/hidrpc"
	"github.com/pion/webrtc/v4"
)

func pointerFrame(x, y int, buttons uint8) hidQueueMessage {
	data := make([]byte, 10)
	data[0] = byte(hidrpc.TypePointerReport)
	binary.BigEndian.PutUint32(data[1:5], uint32(x))
	binary.BigEndian.PutUint32(data[5:9], uint32(y))
	data[9] = buttons
	return hidQueueMessage{DataChannelMessage: webrtc.DataChannelMessage{Data: data}}
}

func nonPointerFrame(t hidrpc.MessageType) hidQueueMessage {
	return hidQueueMessage{DataChannelMessage: webrtc.DataChannelMessage{Data: []byte{byte(t)}}}
}

func decodePointer(t *testing.T, msg hidQueueMessage) (int, int, uint8) {
	t.Helper()
	var m hidrpc.Message
	if err := hidrpc.Unmarshal(msg.Data, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	report, err := m.PointerReport()
	if err != nil {
		t.Fatalf("pointer report: %v", err)
	}
	return report.X, report.Y, report.Button
}

func TestResolveInputBatchCollapsesMovementBurstToLatest(t *testing.T) {
	queue := make(chan hidQueueMessage, 64)
	head := pointerFrame(1, 1, 0)
	for i := 2; i <= 50; i++ {
		queue <- pointerFrame(i, i, 0)
	}

	got := resolveInputBatch(queue, head)

	if len(got) != 1 {
		t.Fatalf("expected 50 movement frames collapsed to 1, got %d", len(got))
	}
	x, y, buttons := decodePointer(t, got[0])
	if x != 50 || y != 50 || buttons != 0 {
		t.Fatalf("expected the latest frame (50, 50, 0), got (%d, %d, %d)", x, y, buttons)
	}
}

func TestResolveInputBatchNeverDropsButtonTransitions(t *testing.T) {
	queue := make(chan hidQueueMessage, 64)
	head := pointerFrame(1, 1, 1)
	queue <- pointerFrame(2, 2, 1) // same buttons: superseded
	queue <- pointerFrame(3, 3, 0) // release: transition, must be applied
	queue <- pointerFrame(4, 4, 0) // same buttons as the release: may absorb it

	got := resolveInputBatch(queue, head)

	// The held drag collapses to its latest frame; the release is then
	// applied - possibly absorbed by the later same-button frame, which
	// carries both the released button state and the fresher position, so
	// no state is lost either way.
	if len(got) != 2 {
		t.Fatalf("expected 2 frames (held move, released move), got %d", len(got))
	}
	x0, y0, b0 := decodePointer(t, got[0])
	if x0 != 2 || y0 != 2 || b0 != 1 {
		t.Fatalf("first frame must be the latest held-button move (2, 2, 1), got (%d, %d, %d)", x0, y0, b0)
	}
	x1, y1, b1 := decodePointer(t, got[1])
	if x1 != 4 || y1 != 4 || b1 != 0 {
		t.Fatalf("second frame must apply the release at the freshest position (4, 4, 0), got (%d, %d, %d)", x1, y1, b1)
	}
}

func TestResolveInputBatchTrailingReleaseSurvivesAlone(t *testing.T) {
	queue := make(chan hidQueueMessage, 64)
	head := pointerFrame(1, 1, 1)
	queue <- pointerFrame(2, 2, 1)
	queue <- pointerFrame(3, 3, 0) // release with no same-button successor

	got := resolveInputBatch(queue, head)

	if len(got) != 2 {
		t.Fatalf("expected 2 frames (held move, release), got %d", len(got))
	}
	x, y, b := decodePointer(t, got[1])
	if x != 3 || y != 3 || b != 0 {
		t.Fatalf("expected the release frame (3, 3, 0), got (%d, %d, %d)", x, y, b)
	}
}

func TestResolveInputBatchFastClickSurvives(t *testing.T) {
	queue := make(chan hidQueueMessage, 64)
	queue <- pointerFrame(10, 10, 0) // release of a click inside this batch

	got := resolveInputBatch(queue, pointerFrame(9, 9, 1)) // press is the head

	if len(got) != 2 {
		t.Fatalf("expected press and release both applied, got %d", len(got))
	}
	if _, _, b := decodePointer(t, got[0]); b != 1 {
		t.Fatal("press must be applied before release")
	}
	if _, _, b := decodePointer(t, got[1]); b != 0 {
		t.Fatal("release must be applied after press")
	}
}

func TestResolveInputBatchPassesWheelAndRelMouseThrough(t *testing.T) {
	queue := make(chan hidQueueMessage, 64)
	head := pointerFrame(1, 1, 0)
	queue <- nonPointerFrame(hidrpc.TypeWheelReport)
	queue <- pointerFrame(2, 2, 0)
	queue <- nonPointerFrame(hidrpc.TypeMouseReport)
	queue <- pointerFrame(3, 3, 0)

	got := resolveInputBatch(queue, head)

	if len(got) != 5 {
		t.Fatalf("expected strict ordering (5 frames), got %d", len(got))
	}
	wantTypes := []hidrpc.MessageType{
		hidrpc.TypePointerReport,
		hidrpc.TypeWheelReport,
		hidrpc.TypePointerReport,
		hidrpc.TypeMouseReport,
		hidrpc.TypePointerReport,
	}
	for i, want := range wantTypes {
		if hidrpc.MessageType(got[i].Data[0]) != want {
			t.Fatalf("frame %d: expected type %d, got %d", i, want, got[i].Data[0])
		}
	}
	x, _, _ := decodePointer(t, got[4])
	if x != 3 {
		t.Fatalf("last pointer frame must be the latest position (3), got %d", x)
	}
}

func TestResolveInputBatchNonPointerHeadDoesNotDrain(t *testing.T) {
	queue := make(chan hidQueueMessage, 64)
	queue <- pointerFrame(1, 1, 0)
	queue <- pointerFrame(2, 2, 0)

	got := resolveInputBatch(queue, nonPointerFrame(hidrpc.TypeWheelReport))

	if len(got) != 1 || hidrpc.MessageType(got[0].Data[0]) != hidrpc.TypeWheelReport {
		t.Fatalf("a wheel head must pass through without draining, got %d frames", len(got))
	}
	if len(queue) != 2 {
		t.Fatalf("queue must still hold the pointer frames for the next wakeup, got %d", len(queue))
	}
}

func TestResolveInputBatchMalformedPointerPassesThrough(t *testing.T) {
	queue := make(chan hidQueueMessage, 64)
	malformed := hidQueueMessage{DataChannelMessage: webrtc.DataChannelMessage{
		Data: []byte{byte(hidrpc.TypePointerReport), 1, 2, 3},
	}}
	queue <- pointerFrame(2, 2, 0)

	got := resolveInputBatch(queue, malformed)

	if len(got) != 2 {
		t.Fatalf("expected malformed frame plus the valid one, got %d", len(got))
	}
	if len(got[0].Data) != 4 {
		t.Fatal("malformed frame must pass through untouched for the consumer to log")
	}
}