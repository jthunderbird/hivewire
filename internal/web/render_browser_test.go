package web

import (
	"os/exec"
	"testing"
)

// TestWebUIRendersIncrementally runs the browser-side checks in testdata under
// node. They cover what Go cannot reach: that a pane appends the events it has
// not shown rather than rebuilding itself from the whole buffer on every frame,
// which is what made a busy pane unusable and discarded anything the viewer had
// opened in it.
//
// node is not required to build or run hivewire, so the test skips when it is
// absent rather than failing.
func TestWebUIRendersIncrementally(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; skipping the browser-side render checks")
	}
	out, err := exec.Command(node, "testdata/render.js").CombinedOutput()
	if err != nil {
		t.Fatalf("render checks failed: %v\n%s", err, out)
	}
	t.Log("\n" + string(out))
}
