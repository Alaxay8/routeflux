package app

import (
	"context"
	"testing"

	"github.com/Alaxay8/routeflux/internal/domain"
	"github.com/Alaxay8/routeflux/internal/store"
)

func TestAutoHealthCacheDoesNotRestoreRemovedNodeMetrics(t *testing.T) {
	fs := store.NewFileStore(t.TempDir())
	subs := []domain.Subscription{{ID: "current", Nodes: []domain.Node{{ID: "current-node"}}}, {ID: "removed", Nodes: []domain.Node{{ID: "removed-node"}}}}
	if err := fs.SaveSubscriptions(subs); err != nil {
		t.Fatal(err)
	}
	state := domain.DefaultRuntimeState()
	state.Mode = domain.SelectionModeAuto
	state.Connected = true
	state.ActiveSubscriptionID = "current"
	state.ActiveNodeID = "current-node"
	state.Health["current-node"] = domain.NodeHealth{NodeID: "current-node", SuccessCount: 12}
	state.Health["removed-node"] = domain.NodeHealth{NodeID: "removed-node", SuccessCount: 9}
	service := NewService(Dependencies{Store: fs})
	if err := service.saveState(state); err != nil {
		t.Fatal(err)
	}
	if err := service.RemoveSubscription(context.Background(), "removed"); err != nil {
		t.Fatal(err)
	}
	persisted, err := fs.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if len(persisted.Health) != 1 {
		t.Fatal("file state did not prune obsolete metrics")
	}
	cached, err := service.loadStateWithAutoHealthCache()
	if err != nil {
		t.Fatal(err)
	}
	if len(cached.Health) != 1 || cached.Health["current-node"].SuccessCount != 12 {
		t.Fatalf("cache restored obsolete metrics: %d entries", len(cached.Health))
	}
}
