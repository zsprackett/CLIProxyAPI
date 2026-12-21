package registry

// Fork-only and temporary. The official model catalog does not list Claude
// Opus 5.6 or Sonnet 5.6 yet, and a catalog refresh replaces the embedded
// models.json, so an entry added there would not last. addForkClaude56Models
// runs on every published catalog instead. It clones the 5.5 entry under the
// 5.6 id only when the catalog has no 5.6 entry, so the upstream entry wins as
// soon as upstream lists the model. Delete this file and its call in
// publishCatalogBytes when the official catalog lists both models.

var forkClaude56Models = []struct {
	base        string
	id          string
	displayName string
}{
	{base: "claude-opus-5-5", id: "claude-opus-5-6", displayName: "Claude Opus 5.6"},
	{base: "claude-sonnet-5-5", id: "claude-sonnet-5-6", displayName: "Claude Sonnet 5.6"},
}

func addForkClaude56Models(catalog *staticModelsJSON) {
	if catalog == nil {
		return
	}
	present := make(map[string]bool, len(catalog.Claude))
	for _, model := range catalog.Claude {
		if model != nil {
			present[model.ID] = true
		}
	}
	for _, add := range forkClaude56Models {
		if present[add.id] {
			continue
		}
		for _, model := range catalog.Claude {
			if model == nil || model.ID != add.base {
				continue
			}
			clone := cloneModelInfo(model)
			clone.ID = add.id
			clone.DisplayName = add.displayName
			catalog.Claude = append(catalog.Claude, clone)
			present[add.id] = true
			break
		}
	}
}
