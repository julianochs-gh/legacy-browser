package org.legacybrowser;

import java.util.ArrayList;
import java.util.List;

import android.content.ContentValues;
import android.content.Context;
import android.database.Cursor;
import android.database.sqlite.SQLiteDatabase;
import android.database.sqlite.SQLiteOpenHelper;

/** Bookmarks and history. */
final class Store extends SQLiteOpenHelper {
    static final class Entry {
        final String url, title;

        Entry(String url, String title) {
            this.url = url;
            this.title = title;
        }

        String label() {
            return title != null && title.length() > 0 ? title + "\n" + url : url;
        }
    }

    Store(Context c) {
        super(c, "browser.db", null, 1);
    }

    @Override
    public void onCreate(SQLiteDatabase db) {
        db.execSQL("CREATE TABLE bookmarks(url TEXT PRIMARY KEY, title TEXT, ts INTEGER)");
        db.execSQL("CREATE TABLE history(url TEXT PRIMARY KEY, title TEXT, ts INTEGER)");
    }

    @Override
    public void onUpgrade(SQLiteDatabase db, int o, int n) {}

    void addBookmark(String url, String title) {
        put("bookmarks", url, title);
    }

    void removeBookmark(String url) {
        getWritableDatabase().delete("bookmarks", "url=?", new String[] {url});
    }

    boolean isBookmarked(String url) {
        Cursor c = getReadableDatabase().rawQuery("SELECT 1 FROM bookmarks WHERE url=?", new String[] {url});
        try {
            return c.moveToFirst();
        } finally {
            c.close();
        }
    }

    void addHistory(String url, String title) {
        put("history", url, title);
        getWritableDatabase().execSQL("DELETE FROM history WHERE url NOT IN (SELECT url FROM history ORDER BY ts DESC LIMIT 500)");
    }

    void clearHistory() {
        getWritableDatabase().delete("history", null, null);
    }

    List<Entry> bookmarks() {
        return list("SELECT url, title FROM bookmarks ORDER BY title COLLATE NOCASE");
    }

    List<Entry> history() {
        return list("SELECT url, title FROM history ORDER BY ts DESC LIMIT 200");
    }

    private void put(String table, String url, String title) {
        ContentValues v = new ContentValues();
        v.put("url", url);
        v.put("title", title);
        v.put("ts", System.currentTimeMillis());
        getWritableDatabase().insertWithOnConflict(table, null, v, SQLiteDatabase.CONFLICT_REPLACE);
    }

    private List<Entry> list(String sql) {
        List<Entry> out = new ArrayList<Entry>();
        Cursor c = getReadableDatabase().rawQuery(sql, null);
        try {
            while (c.moveToNext()) out.add(new Entry(c.getString(0), c.getString(1)));
        } finally {
            c.close();
        }
        return out;
    }
}
