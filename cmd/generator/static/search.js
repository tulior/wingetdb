(function () {
  var form = document.querySelector("[data-search-form]");
  var input = document.querySelector("[data-package-search]");
  var latest = document.querySelector("[data-latest-updates]");
  var panel = document.querySelector("[data-search-panel]");
  var status = document.querySelector("[data-search-status]");
  var results = document.querySelector("[data-search-results]");
  var script = document.currentScript;
  var indexURL = new URL("search-index.json", script && script.src ? script.src : window.location.href);

  if (!input || !latest || !panel || !status || !results) return;

  var ALIASES = {
    "Microsoft.VisualStudioCode": ["vscode", "code"],
    "OpenJS.NodeJS": ["node", "nodejs"],
    "7zip.7zip": ["7zip", "7z"],
    "Git.Git": ["git"],
    "Docker.DockerDesktop": ["docker", "docker desktop"],
    "PostgreSQL.PostgreSQL": ["postgres", "postgresql"]
  };

  var MAX_RESULTS = 50;
  var docsPromise = null;
  var preparedDocs = null;
  var documentFrequency = Object.create(null);

  function normalize(value) {
    return (value || "")
      .normalize("NFKD")
      .replace(/[\u0300-\u036f]/g, "")
      .replace(/([a-z])([A-Z])/g, "$1 $2")
      .replace(/[._\-+/()[\]{}:;,#]/g, " ")
      .toLowerCase()
      .replace(/\s+/g, " ")
      .trim();
  }

  function compact(value) {
    return normalize(value).replace(/\s+/g, "");
  }

  function tokens(value) {
    var normalized = normalize(value);
    return normalized ? normalized.split(" ") : [];
  }

  function unique(values) {
    var seen = Object.create(null);
    var out = [];

    for (var i = 0; i < values.length; i++) {
      var value = normalize(values[i]);
      if (!value || seen[value]) continue;
      seen[value] = true;
      out.push(value);
    }

    return out;
  }

  function acronym(value) {
    var parts = tokens(value).filter(function (part) {
      return part.length > 0;
    });
    if (parts.length < 2) return "";
    return parts.map(function (part) {
      return part.charAt(0);
    }).join("");
  }

  function field(value) {
    var normalized = normalize(value);
    var compacted = normalized.replace(/\s+/g, "");
    var fieldTokens = normalized ? normalized.split(" ") : [];
    var tokenSet = Object.create(null);

    for (var i = 0; i < fieldTokens.length; i++) {
      tokenSet[fieldTokens[i]] = true;
    }

    return {
      raw: value || "",
      norm: normalized,
      compact: compacted,
      tokens: fieldTokens,
      tokenSet: tokenSet
    };
  }

  function aliasListFor(record) {
    var aliases = [];
    var id = record.i || "";

    Object.keys(ALIASES).forEach(function (family) {
      if (id === family || id.indexOf(family + ".") === 0) {
        aliases = aliases.concat(ALIASES[family]);
      }
    });

    var nameAcronym = acronym(record.n);
    var publisherNameAcronym = acronym((record.p || "") + " " + (record.n || ""));
    var nameCompact = compact(record.n);
    var idCompact = compact(record.i);

    if (nameAcronym) aliases.push(nameAcronym);
    if (publisherNameAcronym) aliases.push(publisherNameAcronym);
    if (nameCompact) aliases.push(nameCompact);
    if (idCompact) aliases.push(idCompact);

    return unique(aliases);
  }

  function trigrams(value) {
    var text = compact(value);
    var grams = Object.create(null);
    var count = 0;

    if (text.length < 3) {
      return { grams: grams, count: 0 };
    }

    for (var i = 0; i <= text.length - 3; i++) {
      var gram = text.slice(i, i + 3);
      if (!grams[gram]) {
        grams[gram] = true;
        count++;
      }
    }

    return { grams: grams, count: count };
  }

  function diceSimilarity(queryGrams, candidateGrams) {
    if (!queryGrams.count || !candidateGrams.count) return 0;

    var shared = 0;
    Object.keys(queryGrams.grams).forEach(function (gram) {
      if (candidateGrams.grams[gram]) shared++;
    });

    return (2 * shared) / (queryGrams.count + candidateGrams.count);
  }

  function prepareDocs(records) {
    documentFrequency = Object.create(null);

    preparedDocs = records.map(function (record, index) {
      var aliases = aliasListFor(record);
      var tagText = (record.t || []).join(" ");
      var prepared = {
        index: index,
        raw: record,
        id: field(record.i),
        name: field(record.n),
        publisher: field(record.p),
        version: record.v || "",
        description: field(record.d),
        tags: field(tagText),
        aliases: field(aliases.join(" ")),
        aliasValues: aliases,
        updatedTime: Date.parse(record.u || "") || 0
      };

      prepared.trigramText = [
        prepared.id.norm,
        prepared.name.norm,
        prepared.aliases.norm,
        prepared.tags.norm
      ].join(" ");
      prepared.trigrams = trigrams(prepared.trigramText);

      var docTerms = Object.create(null);
      [prepared.id, prepared.name, prepared.publisher, prepared.tags, prepared.aliases].forEach(function (item) {
        item.tokens.forEach(function (token) {
          docTerms[token] = true;
        });
      });

      Object.keys(docTerms).forEach(function (token) {
        documentFrequency[token] = (documentFrequency[token] || 0) + 1;
      });

      return prepared;
    });

    return preparedDocs;
  }

  function loadIndex() {
    if (preparedDocs) return Promise.resolve(preparedDocs);
    if (docsPromise) return docsPromise;

    docsPromise = fetch(indexURL.href)
      .then(function (response) {
        if (!response.ok) throw new Error("HTTP " + response.status);
        return response.json();
      })
      .then(function (records) {
        return prepareDocs(Array.isArray(records) ? records : []);
      });

    return docsPromise;
  }

  function idf(token, total) {
    var frequency = documentFrequency[token] || 0;
    return 1 + Math.log(1 + total / (1 + frequency)) / 3;
  }

  function fieldTokenScore(item, token, tokenCompact, weight, termIDF) {
    if (!item.norm) return 0;

    var score = 0;
    if (item.tokenSet[token]) {
      score += weight * 3 * termIDF;
    } else {
      for (var i = 0; i < item.tokens.length; i++) {
        if (item.tokens[i].indexOf(token) === 0) {
          score += weight * 2 * termIDF;
          break;
        }
      }
    }

    if (tokenCompact && item.compact.indexOf(tokenCompact) === 0) {
      score += weight * 1.8 * termIDF;
    } else if (item.norm.indexOf(token) >= 0 || (tokenCompact && item.compact.indexOf(tokenCompact) >= 0)) {
      score += weight * 1.1 * termIDF;
    }

    return score;
  }

  function freshnessBoost(updatedTime) {
    if (!updatedTime) return 0;

    var ageDays = (Date.now() - updatedTime) / 86400000;
    if (ageDays <= 7) return 80;
    if (ageDays <= 30) return 40;
    if (ageDays <= 180) return 15;
    return 0;
  }

  function scoreRecord(doc, queryNorm, queryCompact, queryTokens, queryGrams, totalDocs) {
    var score = 0;

    if (doc.id.norm === queryNorm || doc.id.compact === queryCompact) score += 5000;
    if (doc.name.norm === queryNorm || doc.name.compact === queryCompact) score += 3500;
    if (queryNorm && (doc.id.norm.indexOf(queryNorm) === 0 || doc.id.compact.indexOf(queryCompact) === 0)) score += 2500;
    if (queryNorm && (doc.name.norm.indexOf(queryNorm) === 0 || doc.name.compact.indexOf(queryCompact) === 0)) score += 1800;
    if (queryNorm && (doc.id.norm.indexOf(queryNorm) >= 0 || doc.id.compact.indexOf(queryCompact) >= 0)) score += 1200;
    if (queryNorm && (doc.name.norm.indexOf(queryNorm) >= 0 || doc.name.compact.indexOf(queryCompact) >= 0)) score += 900;

    for (var i = 0; i < doc.aliasValues.length; i++) {
      var alias = doc.aliasValues[i];
      var aliasCompact = alias.replace(/\s+/g, "");
      if (alias === queryNorm || aliasCompact === queryCompact) score += 1600;
      else if (alias.indexOf(queryNorm) === 0 || aliasCompact.indexOf(queryCompact) === 0) score += 1000;
    }

    if (doc.tags.tokenSet[queryNorm] || doc.tags.compact === queryCompact) score += 700;
    if (doc.publisher.norm === queryNorm || doc.publisher.compact === queryCompact) score += 300;

    for (var t = 0; t < queryTokens.length; t++) {
      var token = queryTokens[t];
      var tokenCompact = token.replace(/\s+/g, "");
      var termIDF = idf(token, totalDocs);

      score += fieldTokenScore(doc.id, token, tokenCompact, 100, termIDF);
      score += fieldTokenScore(doc.name, token, tokenCompact, 80, termIDF);
      score += fieldTokenScore(doc.aliases, token, tokenCompact, 70, termIDF);
      score += fieldTokenScore(doc.tags, token, tokenCompact, 45, termIDF);
      score += fieldTokenScore(doc.publisher, token, tokenCompact, 25, termIDF);
      score += fieldTokenScore(doc.description, token, tokenCompact, 8, termIDF);
    }

    if (queryCompact.length >= 3 && score < 1200) {
      var similarity = diceSimilarity(queryGrams, doc.trigrams);
      if (similarity >= 0.32) score += similarity * 800;
    }

    if (score > 0) score += freshnessBoost(doc.updatedTime);

    return score;
  }

  function search(query, docs) {
    var queryNorm = normalize(query);
    var queryCompact = queryNorm.replace(/\s+/g, "");
    var queryTokens = queryNorm ? queryNorm.split(" ") : [];
    var queryGrams = trigrams(queryNorm);
    var matches = [];

    if (!queryNorm) return matches;

    for (var i = 0; i < docs.length; i++) {
      var score = scoreRecord(docs[i], queryNorm, queryCompact, queryTokens, queryGrams, docs.length);
      if (score > 0) {
        matches.push({ doc: docs[i], score: score });
      }
    }

    matches.sort(function (a, b) {
      if (b.score !== a.score) return b.score - a.score;
      if (b.doc.updatedTime !== a.doc.updatedTime) return b.doc.updatedTime - a.doc.updatedTime;
      var nameCompare = (a.doc.raw.n || "").localeCompare(b.doc.raw.n || "");
      if (nameCompare !== 0) return nameCompare;
      return (a.doc.raw.i || "").localeCompare(b.doc.raw.i || "");
    });

    return matches;
  }

  function setQueryParam(query) {
    var url = new URL(window.location.href);
    if (query) {
      url.searchParams.set("q", query);
    } else {
      url.searchParams.delete("q");
    }
    history.replaceState(null, "", url);
  }

  function showLatest() {
    latest.classList.remove("is-hidden");
    panel.classList.add("is-hidden");
    status.textContent = "";
    results.textContent = "";
  }

  function showSearch(message) {
    latest.classList.add("is-hidden");
    panel.classList.remove("is-hidden");
    status.textContent = message || "";
  }

  function textNodeElement(tag, className, text) {
    var element = document.createElement(tag);
    if (className) element.className = className;
    element.textContent = text || "";
    return element;
  }

  function displayTimestamp(value) {
    var date = new Date(value || "");
    if (Number.isNaN(date.getTime())) return value || "";

    function pad(number) {
      return String(number).padStart(2, "0");
    }

    return [
      date.getUTCFullYear(),
      "-",
      pad(date.getUTCMonth() + 1),
      "-",
      pad(date.getUTCDate()),
      " ",
      pad(date.getUTCHours()),
      ":",
      pad(date.getUTCMinutes()),
      ":",
      pad(date.getUTCSeconds()),
      " UTC"
    ].join("");
  }

  function appendMetaItem(parent, label, value) {
    if (!value) return;
    if (parent.childNodes.length) parent.appendChild(document.createTextNode(" - "));
    if (label) parent.appendChild(document.createTextNode(label + " "));
    parent.appendChild(document.createTextNode(value));
  }

  function renderResults(matches) {
    results.textContent = "";

    if (matches.length === 0) {
      status.textContent = "No matching packages.";
      return;
    }

    var visible = matches.slice(0, MAX_RESULTS);
    status.textContent = matches.length > MAX_RESULTS
      ? "Showing 50 of " + matches.length + " matches"
      : visible.length + " matches";

    visible.forEach(function (match) {
      var record = match.doc.raw;
      var card = document.createElement("article");
      card.className = "result-card";

      var header = document.createElement("div");
      header.className = "result-header";

      var icon = textNodeElement("div", "package-icon", (record.n || record.i || "#").trim().charAt(0).toUpperCase() || "#");
      var titleWrap = document.createElement("div");
      var title = document.createElement("h3");
      var link = document.createElement("a");
      link.href = record.h || "#";
      link.textContent = record.n || record.i || "Package";
      title.appendChild(link);
      titleWrap.appendChild(title);
      titleWrap.appendChild(textNodeElement("div", "package-id", record.i || ""));

      header.appendChild(icon);
      header.appendChild(titleWrap);

      card.appendChild(header);

      var meta = document.createElement("div");
      meta.className = "result-meta";
      appendMetaItem(meta, "", record.p);
      appendMetaItem(meta, "Version", record.v);
      if (record.u) {
        if (meta.childNodes.length) meta.appendChild(document.createTextNode(" - "));
        meta.appendChild(document.createTextNode("Updated "));
        var time = document.createElement("time");
        time.dateTime = record.u;
        time.textContent = displayTimestamp(record.u);
        meta.appendChild(time);
      }
      card.appendChild(meta);

      card.appendChild(textNodeElement("p", "description", record.d || ""));

      var command = "winget install --id " + (record.i || "");
      var row = document.createElement("div");
      row.className = "command-row";
      row.appendChild(textNodeElement("code", "command", command));

      var copy = document.createElement("button");
      copy.className = "copy small";
      copy.type = "button";
      copy.dataset.copy = command;
      copy.textContent = "Copy";
      row.appendChild(copy);
      card.appendChild(row);

      var open = document.createElement("a");
      open.className = "open";
      open.href = record.h || "#";
      open.textContent = "Open package";
      card.appendChild(open);

      results.appendChild(card);
    });
  }

  function runSearch(options) {
    var query = input.value.trim();
    if (!options || !options.skipURL) setQueryParam(query);

    if (!query) {
      showLatest();
      return;
    }

    showSearch("Loading search index...");

    loadIndex()
      .then(function (docs) {
        renderResults(search(query, docs));
      })
      .catch(function () {
        showSearch("Search index failed to load.");
        results.textContent = "";
      });
  }

  if (form) {
    form.addEventListener("submit", function (event) {
      event.preventDefault();
      runSearch();
    });
  }

  input.addEventListener("focus", function () {
    loadIndex().catch(function () {
      if (input.value.trim()) showSearch("Search index failed to load.");
    });
  });

  input.addEventListener("input", function () {
    runSearch();
  });

  window.addEventListener("popstate", function () {
    var params = new URLSearchParams(window.location.search);
    input.value = params.get("q") || "";
    runSearch({ skipURL: true });
  });

  var initialQuery = new URLSearchParams(window.location.search).get("q") || "";
  if (initialQuery) {
    input.value = initialQuery;
    runSearch({ skipURL: true });
  } else {
    showLatest();
  }
})();
