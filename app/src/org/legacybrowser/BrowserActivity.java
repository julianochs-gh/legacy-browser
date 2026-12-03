package org.legacybrowser;

import java.io.ByteArrayInputStream;
import java.io.File;
import java.io.FileOutputStream;
import java.io.InputStream;
import java.io.OutputStream;
import java.io.RandomAccessFile;
import java.lang.reflect.Method;
import java.net.HttpURLConnection;
import java.net.URL;
import java.net.URLEncoder;
import java.util.List;

import android.app.ActionBar;
import android.app.Activity;
import android.app.AlertDialog;
import android.app.SearchManager;
import android.content.ActivityNotFoundException;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.content.DialogInterface;
import android.content.Intent;
import android.content.SharedPreferences;
import android.graphics.Bitmap;
import android.graphics.Color;
import android.graphics.Typeface;
import android.media.MediaScannerConnection;
import android.net.Uri;
import android.os.Bundle;
import android.os.Environment;
import android.os.Handler;
import android.text.InputType;
import android.util.TypedValue;
import android.view.ContextMenu;
import android.view.Gravity;
import android.view.KeyEvent;
import android.view.Menu;
import android.view.MenuItem;
import android.view.SubMenu;
import android.view.View;
import android.view.inputmethod.EditorInfo;
import android.view.inputmethod.InputMethodManager;
import android.webkit.CookieManager;
import android.webkit.DownloadListener;
import android.webkit.URLUtil;
import android.webkit.WebChromeClient;
import android.webkit.WebResourceResponse;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.AdapterView;
import android.widget.ArrayAdapter;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ListView;
import android.widget.ProgressBar;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;

public class BrowserActivity extends Activity {
    private static final String SEARCH = "https://html.duckduckgo.com/html/?q=";

    private final Handler ui = new Handler();
    private WebView web;
    private EditText address;
    private TextView badge;
    private ProgressBar progress;
    private Store store;
    private SharedPreferences prefs;

    private String pending;      // real URL to open once the engine is up ("" = start page)
    private String currentUrl = "";
    private String currentTitle = "";
    private boolean engineShown;
    private boolean waiting;
    private String shownMessage;

    // ------------------------------------------------------------ setup

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        store = new Store(this);
        prefs = getSharedPreferences("browser", MODE_PRIVATE);
        startService(new Intent(this, EngineService.class));
        buildUi();
        pending = urlFromIntent(getIntent());
        if (pending == null) pending = prefs.getString("lastUrl", "");
        waitForEngine();
    }

    private int dp(float v) {
        return (int) TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_DIP, v, getResources().getDisplayMetrics());
    }

    private void buildUi() {
        // address bar inside the action bar
        LinearLayout bar = new LinearLayout(this);
        bar.setGravity(Gravity.CENTER_VERTICAL);
        badge = new TextView(this);
        badge.setTextSize(11);
        badge.setTypeface(Typeface.DEFAULT_BOLD);
        badge.setTextColor(Color.WHITE);
        badge.setPadding(dp(5), dp(2), dp(5), dp(2));
        badge.setVisibility(View.GONE);
        badge.setOnClickListener(new View.OnClickListener() {
            public void onClick(View v) {
                showSecurityInfo();
            }
        });
        bar.addView(badge);
        address = new EditText(this);
        address.setSingleLine(true);
        address.setTextSize(15);
        address.setHint("Adresse oder Suchbegriff");
        address.setInputType(InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_URI);
        address.setImeOptions(EditorInfo.IME_ACTION_GO);
        address.setSelectAllOnFocus(true);
        address.setOnEditorActionListener(new TextView.OnEditorActionListener() {
            public boolean onEditorAction(TextView v, int actionId, KeyEvent e) {
                go(address.getText().toString());
                return true;
            }
        });
        address.setOnFocusChangeListener(new View.OnFocusChangeListener() {
            public void onFocusChange(View v, boolean has) {
                if (!has) address.setText(currentUrl);
            }
        });
        bar.addView(address, new LinearLayout.LayoutParams(0, -2, 1));

        ActionBar ab = getActionBar();
        ab.setDisplayShowTitleEnabled(false);
        ab.setDisplayShowHomeEnabled(false);
        ab.setDisplayShowCustomEnabled(true);
        ab.setCustomView(bar, new ActionBar.LayoutParams(-1, -2));

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        progress = new ProgressBar(this, null, android.R.attr.progressBarStyleHorizontal);
        progress.setMax(100);
        progress.setVisibility(View.GONE);
        root.addView(progress, new LinearLayout.LayoutParams(-1, dp(4)));

        web = new WebView(this);
        configure(web);
        registerForContextMenu(web);
        root.addView(web, new LinearLayout.LayoutParams(-1, 0, 1));
        setContentView(root);
    }

    /** Locks the old WebView down: no JavaScript, no plugins, no file access, no direct network. */
    private void configure(WebView w) {
        WebSettings ws = w.getSettings();
        ws.setJavaScriptEnabled(false);
        ws.setJavaScriptCanOpenWindowsAutomatically(false);
        ws.setSupportMultipleWindows(false);
        ws.setAllowFileAccess(false);
        ws.setAllowContentAccess(false);
        ws.setGeolocationEnabled(false);
        ws.setDomStorageEnabled(false);
        ws.setDatabaseEnabled(false);
        ws.setSaveFormData(false);
        ws.setBuiltInZoomControls(true);
        ws.setDisplayZoomControls(false);
        ws.setUseWideViewPort(true);
        ws.setLoadWithOverviewMode(true);
        ws.setLoadsImagesAutomatically(prefs.getBoolean("images", true));
        ws.setTextZoom(prefs.getInt("zoom", 100));
        // APIs that were removed from newer SDKs: call them only if present
        invoke(ws, "setSavePassword", boolean.class, false);
        invoke(ws, "setAppCacheEnabled", boolean.class, false);
        try {
            Class<?> ps = Class.forName("android.webkit.WebSettings$PluginState");
            Object off = ps.getField("OFF").get(null);
            ws.getClass().getMethod("setPluginState", ps).invoke(ws, off);
        } catch (Throwable ignored) {
        }
        CookieManager.getInstance().setAcceptCookie(false); // cookies live in the engine

        w.setWebViewClient(new Client());
        w.setWebChromeClient(new WebChromeClient() {
            @Override
            public void onProgressChanged(WebView view, int p) {
                progress.setProgress(p);
                progress.setVisibility(p < 100 ? View.VISIBLE : View.GONE);
            }

            @Override
            public void onReceivedTitle(WebView view, String title) {
                currentTitle = title;
            }
        });
        w.setDownloadListener(new DownloadListener() {
            public void onDownloadStart(String url, String ua, String disposition, String mime, long length) {
                download(url, URLUtil.guessFileName(url, disposition, mime), mime);
            }
        });
    }

    private static void invoke(Object target, String name, Class<?> type, Object arg) {
        try {
            Method m = target.getClass().getMethod(name, type);
            m.invoke(target, arg);
        } catch (Throwable ignored) {
        }
    }

    // ------------------------------------------------------------ engine & URLs

    private void waitForEngine() {
        if (waiting) return;
        waiting = true;
        pollEngine();
    }

    private void pollEngine() {
        if (EngineService.ready()) {
            final String mode = prefs.getString("mode", "normal");
            new Thread(new Runnable() {
                public void run() {
                    httpGet("/set?mode=" + mode);
                    ui.post(new Runnable() {
                        public void run() {
                            waiting = false;
                            engineShown = true;
                            shownMessage = null;
                            String target = pending;
                            pending = null;
                            open(target);
                        }
                    });
                }
            }).start();
            return;
        }
        String err = EngineService.error;
        if (err != null) {
            showMessage("Die Engine läuft nicht", err + "\n\nMenü → „Engine neu starten“");
        } else if (!engineShown) {
            showMessage("LegacyBrowser", "Sichere Engine wird gestartet…");
        }
        ui.postDelayed(new Runnable() {
            public void run() {
                pollEngine();
            }
        }, 400);
    }

    private void showMessage(String title, String text) {
        if ((title + text).equals(shownMessage)) return;
        shownMessage = title + text;
        String html = "<html><body style='font-family:sans-serif;padding:16px'><h3>" + TextUtilsHtml.escape(title)
                + "</h3><pre style='white-space:pre-wrap;font-size:13px'>" + TextUtilsHtml.escape(text) + "</pre></body></html>";
        web.loadDataWithBaseURL(null, html, "text/html", "utf-8", null);
    }

    private String local(String realUrl) {
        if (realUrl == null || realUrl.length() == 0) return EngineService.base() + "/home";
        try {
            return EngineService.base() + "/v?u=" + URLEncoder.encode(realUrl, "UTF-8");
        } catch (Exception e) {
            return EngineService.base() + "/home";
        }
    }

    /** Extracts the real web address from an engine URL (any port/token). */
    static String realUrl(String localUrl) {
        if (localUrl == null || !localUrl.startsWith("http://127.0.0.1:")) return null;
        Uri u = Uri.parse(localUrl);
        String path = u.getPath() == null ? "" : u.getPath();
        if (path.endsWith("/home")) return "";
        if (path.endsWith("/v") || path.endsWith("/raw")) {
            String real = u.getQueryParameter("u");
            if (real != null) {
                String frag = u.getFragment();
                return frag != null && frag.length() > 0 ? real + "#" + frag : real;
            }
        }
        return null;
    }

    private boolean isCurrentEngine(String url) {
        return EngineService.ready() && url != null && url.startsWith(EngineService.base() + "/");
    }

    private void open(String realUrl) {
        if (!EngineService.ready()) {
            pending = realUrl;
            waitForEngine();
            return;
        }
        web.loadUrl(local(realUrl));
    }

    private void go(String input) {
        String s = input.trim();
        if (s.length() == 0) return;
        String url;
        if (s.matches("(?i)^https?://.*")) {
            url = s;
        } else if (!s.contains(" ") && s.contains(".") && !s.endsWith(".")) {
            url = "https://" + s;
        } else {
            url = SEARCH + Uri.encode(s);
        }
        hideKeyboard();
        web.requestFocus();
        open(url);
    }

    private void hideKeyboard() {
        InputMethodManager imm = (InputMethodManager) getSystemService(Context.INPUT_METHOD_SERVICE);
        imm.hideSoftInputFromWindow(address.getWindowToken(), 0);
    }

    private void updateAddress(String localUrl) {
        String real = realUrl(localUrl);
        if (real == null) return;
        currentUrl = real;
        if (!address.hasFocus()) address.setText(real);
        if (real.length() == 0) {
            badge.setVisibility(View.GONE);
        } else if (real.startsWith("https://")) {
            badge.setText("HTTPS");
            badge.setBackgroundColor(0xFF2E7D32);
            badge.setVisibility(View.VISIBLE);
        } else {
            badge.setText("HTTP!");
            badge.setBackgroundColor(0xFFE65100);
            badge.setVisibility(View.VISIBLE);
        }
    }

    private class Client extends WebViewClient {
        @Override
        public boolean shouldOverrideUrlLoading(WebView view, String url) {
            if (isCurrentEngine(url)) return false;
            String low = url.toLowerCase();
            if (low.startsWith("mailto:") || low.startsWith("tel:") || low.startsWith("sms:") || low.startsWith("geo:")) {
                try {
                    startActivity(new Intent(Intent.ACTION_VIEW, Uri.parse(url)));
                } catch (ActivityNotFoundException e) {
                    toast("Keine App dafür gefunden");
                }
                return true;
            }
            String real = realUrl(url); // link from an older engine session
            if (real == null && (low.startsWith("http://") || low.startsWith("https://"))) real = url;
            if (real != null) open(real);
            return true; // everything else (javascript:, intent:, file:...) is blocked
        }

        @Override
        public WebResourceResponse shouldInterceptRequest(WebView view, String url) {
            if (isCurrentEngine(url) || url.startsWith("data:") || url.startsWith("about:")) return null;
            // Nothing may bypass the engine.
            return new WebResourceResponse("text/plain", "utf-8", new ByteArrayInputStream(new byte[0]));
        }

        @Override
        public void onPageStarted(WebView view, String url, Bitmap favicon) {
            updateAddress(url);
        }

        @Override
        public void onPageFinished(WebView view, String url) {
            updateAddress(url);
            String real = realUrl(url);
            if (real != null && real.length() > 0) store.addHistory(real, view.getTitle());
        }

        @Override
        public void onReceivedError(WebView view, int code, String desc, String failingUrl) {
            // the engine restarted with a new port/token: reopen through the new one
            String real = realUrl(failingUrl);
            if (real != null && EngineService.ready() && !isCurrentEngine(failingUrl)) {
                open(real);
            } else if (!EngineService.ready()) {
                pending = real;
                waitForEngine();
            }
        }
    }

    // ------------------------------------------------------------ intents

    private String urlFromIntent(Intent i) {
        if (i == null) return null;
        if (Intent.ACTION_VIEW.equals(i.getAction()) && i.getData() != null) return i.getData().toString();
        if (Intent.ACTION_WEB_SEARCH.equals(i.getAction())) {
            String q = i.getStringExtra(SearchManager.QUERY);
            if (q != null) return SEARCH + Uri.encode(q);
        }
        return null;
    }

    @Override
    protected void onNewIntent(Intent intent) {
        super.onNewIntent(intent);
        String u = urlFromIntent(intent);
        if (u != null) open(u);
    }

    @Override
    protected void onPause() {
        prefs.edit().putString("lastUrl", currentUrl).commit();
        super.onPause();
    }

    @Override
    public void onBackPressed() {
        if (web.canGoBack()) {
            web.goBack();
        } else {
            super.onBackPressed();
        }
    }

    // ------------------------------------------------------------ menu

    private static final int M_BACK = 1, M_FWD = 2, M_RELOAD = 3, M_HOME = 4, M_BOOKMARK = 5, M_BOOKMARKS = 6,
            M_HISTORY = 7, M_NORMAL = 10, M_SIMPLE = 11, M_READER = 12, M_IMAGES = 13, M_SHARE = 14,
            M_CLEAR = 15, M_LOG = 16, M_RESTART = 17, M_ZOOM = 20, M_SECURITY = 30;

    @Override
    public boolean onCreateOptionsMenu(Menu menu) {
        menu.add(0, M_BACK, 0, "Zurück");
        menu.add(0, M_FWD, 0, "Vorwärts");
        menu.add(0, M_RELOAD, 0, "Neu laden");
        menu.add(0, M_HOME, 0, "Startseite");
        menu.add(0, M_BOOKMARK, 0, "Lesezeichen setzen");
        menu.add(0, M_BOOKMARKS, 0, "Lesezeichen…");
        menu.add(0, M_HISTORY, 0, "Verlauf…");
        SubMenu view = menu.addSubMenu(0, 0, 0, "Ansicht");
        view.add(1, M_NORMAL, 0, "Normal (Seitenlayout)");
        view.add(1, M_SIMPLE, 0, "Einfach (ohne Seiten-Design)");
        view.add(1, M_READER, 0, "Lesemodus (nur Artikel)");
        view.setGroupCheckable(1, true, true);
        menu.add(0, M_IMAGES, 0, "Bilder laden").setCheckable(true);
        SubMenu zoom = menu.addSubMenu(0, 0, 0, "Schriftgröße");
        int[] zooms = {85, 100, 115, 130, 150, 175};
        for (int z : zooms) zoom.add(2, M_ZOOM + z, 0, z + " %");
        zoom.setGroupCheckable(2, true, true);
        menu.add(0, M_SHARE, 0, "Seite teilen");
        menu.add(0, M_SECURITY, 0, "Sicherheit dieser Seite");
        menu.add(0, M_CLEAR, 0, "Verlauf & Cookies löschen");
        menu.add(0, M_LOG, 0, "Engine-Log");
        menu.add(0, M_RESTART, 0, "Engine neu starten");
        return true;
    }

    @Override
    public boolean onPrepareOptionsMenu(Menu menu) {
        menu.findItem(M_BACK).setEnabled(web.canGoBack());
        menu.findItem(M_FWD).setEnabled(web.canGoForward());
        boolean bm = currentUrl.length() > 0 && store.isBookmarked(currentUrl);
        menu.findItem(M_BOOKMARK).setTitle(bm ? "Lesezeichen entfernen" : "Lesezeichen setzen");
        menu.findItem(M_BOOKMARK).setEnabled(currentUrl.length() > 0);
        String mode = prefs.getString("mode", "normal");
        menu.findItem("simple".equals(mode) ? M_SIMPLE : "reader".equals(mode) ? M_READER : M_NORMAL).setChecked(true);
        menu.findItem(M_IMAGES).setChecked(prefs.getBoolean("images", true));
        MenuItem z = menu.findItem(M_ZOOM + prefs.getInt("zoom", 100));
        if (z != null) z.setChecked(true);
        return true;
    }

    @Override
    public boolean onOptionsItemSelected(MenuItem item) {
        int id = item.getItemId();
        if (id > M_ZOOM && id < M_SECURITY) {
            int zoom = id - M_ZOOM;
            prefs.edit().putInt("zoom", zoom).commit();
            web.getSettings().setTextZoom(zoom);
            return true;
        }
        switch (id) {
            case M_BACK:
                if (web.canGoBack()) web.goBack();
                return true;
            case M_FWD:
                if (web.canGoForward()) web.goForward();
                return true;
            case M_RELOAD:
                if (currentUrl != null) open(currentUrl);
                return true;
            case M_HOME:
                open("");
                return true;
            case M_BOOKMARK:
                if (store.isBookmarked(currentUrl)) {
                    store.removeBookmark(currentUrl);
                    toast("Lesezeichen entfernt");
                } else {
                    store.addBookmark(currentUrl, currentTitle);
                    toast("Lesezeichen gespeichert");
                }
                return true;
            case M_BOOKMARKS:
                showList("Lesezeichen", store.bookmarks(), true);
                return true;
            case M_HISTORY:
                showList("Verlauf", store.history(), false);
                return true;
            case M_NORMAL:
            case M_SIMPLE:
            case M_READER:
                setMode(id == M_SIMPLE ? "simple" : id == M_READER ? "reader" : "normal");
                return true;
            case M_IMAGES:
                boolean on = !prefs.getBoolean("images", true);
                prefs.edit().putBoolean("images", on).commit();
                web.getSettings().setLoadsImagesAutomatically(on);
                toast(on ? "Bilder werden geladen" : "Bilder aus (spart Daten)");
                return true;
            case M_SHARE:
                if (currentUrl.length() > 0) {
                    Intent s = new Intent(Intent.ACTION_SEND);
                    s.setType("text/plain");
                    s.putExtra(Intent.EXTRA_TEXT, currentUrl);
                    startActivity(Intent.createChooser(s, "Seite teilen"));
                }
                return true;
            case M_SECURITY:
                showSecurityInfo();
                return true;
            case M_CLEAR:
                new AlertDialog.Builder(this).setMessage("Verlauf und alle Cookies (Anmeldungen) löschen?")
                        .setPositiveButton("Löschen", new DialogInterface.OnClickListener() {
                            public void onClick(DialogInterface d, int w) {
                                store.clearHistory();
                                web.clearHistory();
                                web.clearCache(true);
                                new Thread(new Runnable() {
                                    public void run() {
                                        httpGet("/clear");
                                    }
                                }).start();
                                toast("Gelöscht");
                            }
                        }).setNegativeButton("Abbrechen", null).show();
                return true;
            case M_LOG:
                showLog();
                return true;
            case M_RESTART:
                Intent r = new Intent(this, EngineService.class);
                r.setAction(EngineService.ACTION_RESTART);
                EngineService.port = 0;
                startService(r);
                pending = currentUrl;
                engineShown = false;
                ui.postDelayed(new Runnable() {
                    public void run() {
                        waitForEngine();
                    }
                }, 800);
                return true;
        }
        return super.onOptionsItemSelected(item);
    }

    private void setMode(final String mode) {
        prefs.edit().putString("mode", mode).commit();
        new Thread(new Runnable() {
            public void run() {
                httpGet("/set?mode=" + mode);
                ui.post(new Runnable() {
                    public void run() {
                        open(currentUrl);
                    }
                });
            }
        }).start();
    }

    private void showList(String title, final List<Store.Entry> entries, final boolean bookmarks) {
        if (entries.isEmpty()) {
            toast(bookmarks ? "Noch keine Lesezeichen" : "Verlauf ist leer");
            return;
        }
        String[] labels = new String[entries.size()];
        for (int i = 0; i < labels.length; i++) labels[i] = entries.get(i).label();
        ListView lv = new ListView(this);
        lv.setAdapter(new ArrayAdapter<String>(this, android.R.layout.simple_list_item_1, labels));
        final AlertDialog d = new AlertDialog.Builder(this).setTitle(title).setView(lv)
                .setNegativeButton("Schließen", null).create();
        lv.setOnItemClickListener(new AdapterView.OnItemClickListener() {
            public void onItemClick(AdapterView<?> p, View v, int pos, long id) {
                d.dismiss();
                open(entries.get(pos).url);
            }
        });
        if (bookmarks) {
            lv.setOnItemLongClickListener(new AdapterView.OnItemLongClickListener() {
                public boolean onItemLongClick(AdapterView<?> p, View v, int pos, long id) {
                    store.removeBookmark(entries.get(pos).url);
                    d.dismiss();
                    toast("Lesezeichen entfernt");
                    return true;
                }
            });
        }
        d.show();
    }

    private void showSecurityInfo() {
        String msg;
        if (currentUrl.length() == 0) {
            msg = "Startseite des Browsers.";
        } else if (currentUrl.startsWith("https://")) {
            msg = "Verschlüsselte Verbindung (TLS 1.2/1.3). Das Zertifikat wurde mit aktuellen Stammzertifikaten geprüft.\n\n"
                    + "JavaScript ist abgeschaltet, Bilder werden neu kodiert, Werbe- und Tracking-Server sind gesperrt.";
        } else {
            msg = "UNVERSCHLÜSSELTE Verbindung (HTTP). Inhalte können unterwegs mitgelesen oder verändert werden – "
                    + "keine Passwörter oder persönlichen Daten eingeben.";
        }
        new AlertDialog.Builder(this).setTitle("Sicherheit").setMessage(msg).setPositiveButton("OK", null).show();
    }

    private void showLog() {
        String text;
        try {
            File f = new File(getFilesDir(), "engine.log");
            RandomAccessFile raf = new RandomAccessFile(f, "r");
            long start = Math.max(0, raf.length() - 10000);
            byte[] buf = new byte[(int) (raf.length() - start)];
            raf.seek(start);
            raf.readFully(buf);
            raf.close();
            text = new String(buf, "UTF-8");
        } catch (Exception e) {
            text = "Kein Log vorhanden";
        }
        if (EngineService.error != null) text = EngineService.error + "\n----\n" + text;
        TextView tv = new TextView(this);
        tv.setText(text);
        tv.setTextSize(11);
        tv.setTypeface(Typeface.MONOSPACE);
        tv.setTextIsSelectable(true);
        tv.setPadding(dp(8), dp(8), dp(8), dp(8));
        ScrollView sv = new ScrollView(this);
        sv.addView(tv);
        new AlertDialog.Builder(this).setTitle("Engine-Log").setView(sv).setPositiveButton("Schließen", null).show();
    }

    // ------------------------------------------------------------ long press on links/images

    @Override
    public void onCreateContextMenu(ContextMenu menu, View v, ContextMenu.ContextMenuInfo info) {
        WebView.HitTestResult hit = web.getHitTestResult();
        if (hit == null || hit.getExtra() == null) return;
        final String extra = hit.getExtra();
        int type = hit.getType();
        if (type == WebView.HitTestResult.SRC_ANCHOR_TYPE || type == WebView.HitTestResult.SRC_IMAGE_ANCHOR_TYPE) {
            final String real = realUrl(extra) != null ? realUrl(extra) : extra;
            menu.setHeaderTitle(real);
            menu.add("Link öffnen").setOnMenuItemClickListener(new MenuItem.OnMenuItemClickListener() {
                public boolean onMenuItemClick(MenuItem i) {
                    open(real);
                    return true;
                }
            });
            menu.add("Link kopieren").setOnMenuItemClickListener(new MenuItem.OnMenuItemClickListener() {
                public boolean onMenuItemClick(MenuItem i) {
                    ClipboardManager cm = (ClipboardManager) getSystemService(CLIPBOARD_SERVICE);
                    cm.setPrimaryClip(ClipData.newPlainText("Link", real));
                    toast("Link kopiert");
                    return true;
                }
            });
            menu.add("Link teilen").setOnMenuItemClickListener(new MenuItem.OnMenuItemClickListener() {
                public boolean onMenuItemClick(MenuItem i) {
                    Intent s = new Intent(Intent.ACTION_SEND);
                    s.setType("text/plain");
                    s.putExtra(Intent.EXTRA_TEXT, real);
                    startActivity(Intent.createChooser(s, "Link teilen"));
                    return true;
                }
            });
        }
        if (type == WebView.HitTestResult.IMAGE_TYPE || type == WebView.HitTestResult.SRC_IMAGE_ANCHOR_TYPE) {
            String imgReal = null;
            if (extra.startsWith("http://127.0.0.1:")) imgReal = Uri.parse(extra).getQueryParameter("u");
            if (imgReal != null) {
                final String img = imgReal;
                menu.add("Bild speichern").setOnMenuItemClickListener(new MenuItem.OnMenuItemClickListener() {
                    public boolean onMenuItemClick(MenuItem i) {
                        try {
                            download(EngineService.base() + "/raw?u=" + URLEncoder.encode(img, "UTF-8"),
                                    URLUtil.guessFileName(img, null, "image/jpeg"), "image/*");
                        } catch (Exception ignored) {
                        }
                        return true;
                    }
                });
            }
        }
    }

    // ------------------------------------------------------------ downloads

    private void download(final String engineUrl, String name, final String mime) {
        if (!Environment.MEDIA_MOUNTED.equals(Environment.getExternalStorageState())) {
            toast("Kein Speicher (SD-Karte) verfügbar");
            return;
        }
        File dir = new File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), "LegacyBrowser");
        dir.mkdirs();
        File f = new File(dir, name.replace('/', '_'));
        for (int i = 1; f.exists(); i++) {
            int dot = name.lastIndexOf('.');
            f = new File(dir, dot > 0 ? name.substring(0, dot) + "-" + i + name.substring(dot) : name + "-" + i);
        }
        final File target = f;
        toast("Download gestartet: " + target.getName());
        new Thread(new Runnable() {
            public void run() {
                String err = null;
                String type = mime;
                try {
                    HttpURLConnection c = (HttpURLConnection) new URL(engineUrl).openConnection();
                    c.setConnectTimeout(5000);
                    c.setReadTimeout(120000);
                    if (c.getResponseCode() >= 400) throw new Exception("HTTP " + c.getResponseCode());
                    if (c.getContentType() != null) type = c.getContentType().split(";")[0].trim();
                    InputStream in = c.getInputStream();
                    OutputStream out = new FileOutputStream(target);
                    try {
                        byte[] buf = new byte[16384];
                        int n;
                        while ((n = in.read(buf)) > 0) out.write(buf, 0, n);
                    } finally {
                        in.close();
                        out.close();
                        c.disconnect();
                    }
                    MediaScannerConnection.scanFile(BrowserActivity.this, new String[] {target.getAbsolutePath()}, null, null);
                } catch (Exception e) {
                    err = e.getMessage();
                    target.delete();
                }
                final String fe = err;
                final String ft = type;
                ui.post(new Runnable() {
                    public void run() {
                        if (fe != null) {
                            toast("Download fehlgeschlagen: " + fe);
                            return;
                        }
                        new AlertDialog.Builder(BrowserActivity.this).setTitle("Download fertig")
                                .setMessage(target.getAbsolutePath())
                                .setPositiveButton("Öffnen", new DialogInterface.OnClickListener() {
                                    public void onClick(DialogInterface d, int w) {
                                        Intent i = new Intent(Intent.ACTION_VIEW);
                                        i.setDataAndType(Uri.fromFile(target), ft == null ? "*/*" : ft);
                                        try {
                                            startActivity(i);
                                        } catch (ActivityNotFoundException e) {
                                            toast("Keine App zum Öffnen gefunden");
                                        }
                                    }
                                }).setNegativeButton("OK", null).show();
                    }
                });
            }
        }).start();
    }

    // ------------------------------------------------------------ helpers

    private static void httpGet(String path) {
        try {
            HttpURLConnection c = (HttpURLConnection) new URL(EngineService.base() + path).openConnection();
            c.setConnectTimeout(3000);
            c.setReadTimeout(5000);
            c.getResponseCode();
            c.disconnect();
        } catch (Exception ignored) {
        }
    }

    private void toast(String s) {
        Toast.makeText(this, s, Toast.LENGTH_LONG).show();
    }

    /** Minimal HTML escaping for the built-in message pages. */
    static final class TextUtilsHtml {
        static String escape(String s) {
            return s.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;");
        }
    }
}
