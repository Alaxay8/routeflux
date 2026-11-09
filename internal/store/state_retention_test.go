package store_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Alaxay8/routeflux/internal/domain"
	"github.com/Alaxay8/routeflux/internal/store"
)

func TestRuntimeStatePrunesObsoleteSubscriptionMetrics(t *testing.T) {
	for _, operation := range []string{"load", "save"} {
		t.Run(operation, func(t *testing.T) {
			root := t.TempDir()
			fs := store.NewFileStore(root)
			if err := fs.SaveSubscriptions([]domain.Subscription{
				{ID: "current-sub", Nodes: []domain.Node{{ID: "current-node"}}},
			}); err != nil {
				t.Fatal(err)
			}
			state := domain.DefaultRuntimeState()
			state.ActiveNodeID = "active-node"
			state.Connected = true
			state.Health["current-node"] = domain.NodeHealth{NodeID: "current-node", SuccessCount: 42}
			state.Health["active-node"] = domain.NodeHealth{NodeID: "active-node", SuccessCount: 7}
			for i := range 13000 {
				id := fmt.Sprintf("obsolete-%d", i)
				state.Health[id] = domain.NodeHealth{NodeID: id}
			}
			state.LastRefreshAt["current-sub"] = time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
			state.LastRefreshAt["removed-sub"] = state.LastRefreshAt["current-sub"]
			path := filepath.Join(root, "state.json")
			if operation == "load" {
				// Model a state file written by an older release.
				if err := store.AtomicWriteJSON(path, state); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := fs.SaveState(state); err != nil {
					t.Fatal(err)
				}
				if len(state.Health) != 13002 || len(state.LastRefreshAt) != 2 {
					t.Fatal("saving must not mutate the caller's maps")
				}
			}
			var got domain.RuntimeState
			if operation == "load" {
				var err error
				got, err = fs.LoadState()
				if err != nil {
					t.Fatal(err)
				}
			} else {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(data, &got); err != nil {
					t.Fatal(err)
				}
			}
			if len(got.Health) != 2 || got.Health["current-node"].SuccessCount != 42 || got.Health["active-node"].SuccessCount != 7 {
				t.Fatalf("expected only current and active node metrics, got %d entries", len(got.Health))
			}
			if len(got.LastRefreshAt) != 1 || got.LastRefreshAt["current-sub"].IsZero() || !got.Connected {
				t.Fatal("expected current refresh timestamp and connection to survive cleanup")
			}
		})
	}
}

func TestStateCleanupRejectsUnreadableInventory(t *testing.T) {
	root := t.TempDir()
	fs := store.NewFileStore(root)
	state := domain.DefaultRuntimeState()
	state.Health["node"] = domain.NodeHealth{NodeID: "node"}
	path := filepath.Join(root, "state.json")
	if err := store.AtomicWriteJSON(path, state); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "subscriptions.json"), []byte("invalid JSON"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.LoadState(); err == nil {
		t.Fatal("expected inventory error instead of discarding metrics")
	}
	if err := fs.SaveState(state); err == nil {
		t.Fatal("expected inventory error instead of overwriting state")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("inventory error must leave persisted state unchanged")
	}
}
